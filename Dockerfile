# syntax=docker/dockerfile:1

FROM ubuntu:24.04 AS tools
RUN apt-get update && apt-get install -y --no-install-recommends \
      ca-certificates g++ gcc git make nasm pkg-config \
      libegl-dev libgl-dev libopus-dev libspeexdsp-dev libvpx-dev libyuv-dev && \
    rm -rf /var/lib/apt/lists/*

# The emulator core, pinned to one commit. Save states made with one version may not load in another;
# the games' own saves always do.
FROM tools AS core
WORKDIR /core
RUN git init -q . && \
    git fetch -q --depth 1 https://github.com/libretro/mupen64plus-libretro-nx 8623e490a8773fcb6c10f424cebbdb0ac44e88ea && \
    git checkout -q FETCH_HEAD && \
    make -j"$(nproc)" platform=unix ARCH=x86_64 >/tmp/build.log 2>&1 || { tail -30 /tmp/build.log; exit 1; }; \
    strip mupen64plus_next_libretro.so

FROM tools AS player
COPY --from=core /core/libretro-common/include/libretro.h /src/
COPY player/player.c /src/
RUN gcc -O2 -Wall -Wextra -I/src /src/player.c -o /player \
      $(pkg-config --cflags --libs vpx opus speexdsp egl gl) -lyuv -ldl -lm -lpthread

FROM golang:1.27-alpine AS server
WORKDIR /src
COPY server/go.mod server/go.sum ./
RUN go mod download
COPY server/ ./
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /n64web .

FROM ubuntu:24.04
# Mesa draws on Intel and AMD cards, and on the processor when there's no card. NVIDIA's container
# toolkit adds its own driver when the container starts.
RUN apt-get update && apt-get install -y --no-install-recommends \
      libegl1 libgl1 libegl-mesa0 libgl1-mesa-dri libopus0 libspeexdsp1 libvpx9 libyuv0 && \
    rm -rf /var/lib/apt/lists/* && mkdir -p /data && chown 1000:1000 /data
COPY --from=core /core/mupen64plus_next_libretro.so /core/LICENSE /app/
COPY --from=player /player /app/player
COPY --from=server /n64web /app/n64web
COPY web/ /app/web/
VOLUME /data
EXPOSE 8080 8065/tcp 8065/udp
# Closing games writes their last save, so give it time.
STOPSIGNAL SIGTERM
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s CMD ["/app/n64web", "healthcheck"]
# Starts as root only to find the graphics card's group, then becomes user 1000. See becomeUser.
ENTRYPOINT ["/app/n64web"]
