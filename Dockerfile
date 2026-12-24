# syntax=docker/dockerfile:1
FROM golang:1.27-alpine AS build

# The emulator comes from npm, pinned by checksum, and only the parts the N64 needs are kept.
# When changing the version, also change the folder name in web/app.js. Save states made with one
# version may not load in another; the games' own saves always do.
ADD --checksum=sha256:8033a18a3398cae5efd7a4c12a633b10672435977290959633d671365b589639 https://registry.npmjs.org/@emulatorjs/emulatorjs/-/emulatorjs-4.2.3.tgz /tmp/emulator.tgz
ADD --checksum=sha256:2b8952aabbe32dc620cbde31b4456a16d7ff96116f471283699dc9ae09724417 https://registry.npmjs.org/@emulatorjs/core-mupen64plus_next/-/core-mupen64plus_next-4.2.3.tgz /tmp/core.tgz
RUN set -e; mkdir /tmp/emulator /tmp/core; \
    tar xzf /tmp/emulator.tgz -C /tmp/emulator --strip-components=1; \
    tar xzf /tmp/core.tgz -C /tmp/core --strip-components=1; \
    out=/out/web/emulator/4.2.3; mkdir -p $out/cores/reports $out/compression /out/data; \
    cd /tmp/emulator/data; \
    for f in emulator nipplejs shaders storage gamepad GameManager socket.io.min compression; do \
      cat src/$f.js; echo ';'; \
    done > $out/emulator.js; \
    cp emulator.css $out/; cp compression/extract7z.js $out/compression/; cp ../LICENSE $out/; \
    cp /tmp/core/mupen64plus_next-wasm.data /tmp/core/mupen64plus_next-legacy-wasm.data $out/cores/; \
    cp /tmp/core/reports/mupen64plus_next.json $out/cores/reports/; \
    gzip -9 -k $out/emulator.js $out/emulator.css $out/compression/extract7z.js

WORKDIR /src
COPY server/ ./
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/n64web .
COPY web/ /out/web/

FROM scratch
COPY --from=build /out/n64web /n64web
COPY --from=build /out/web /web
# A new volume mounted here takes on this folder's owner, so saves work without running as root.
COPY --from=build --chown=1000:1000 /out/data /data
USER 1000:1000
VOLUME /data
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=5s --start-period=5s CMD ["/n64web", "healthcheck"]
ENTRYPOINT ["/n64web"]
