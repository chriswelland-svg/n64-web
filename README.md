# N64 in the browser

A web page for playing N64 ROMs. The server runs the game and streams the picture and sound; the
browser only sends button presses. So games run equally well on a phone, a TV or an old laptop, and
you can stop on one device and carry on with another.

- **ROMs:** keep one on the server, and anyone who opens the page can pick it from any device. Or
  play it once: it's held in the server's memory while you play and never written to disk.
- **Saves** are kept on the server. Save inside the game as usual, or use the four save states.
- **Controls:** keyboard, touch, or up to four gamepads, all of which can be changed on the page.

## Deploy with Portainer

You need a 64-bit Intel or AMD server, with internet access for the first deployment, which builds
everything and takes a few minutes.

1. **Stacks > Add stack**, name it `n64`, and choose **Repository**.
2. Fill in:
   - Repository URL: `https://github.com/chriswelland-svg/n64-web`
   - Repository reference: `refs/heads/main`
   - Compose path, depending on the server's graphics card:

     | Graphics card | Compose path |
     |---|---|
     | NVIDIA | `docker-compose.nvidia.yml` |
     | Intel or AMD, built-in graphics included | `docker-compose.intel-amd.yml` |
     | None | `docker-compose.yml` |

3. **Deploy the stack**, then open `http://<your server>:8064`.

Two ports are used: **8064** for the page and **8065** (UDP and TCP) for the video. Both must be
reachable from the devices you play on. Without Portainer:
`docker compose -f docker-compose.nvidia.yml up -d --build`.

### Use the graphics card

The bottom of the page says what games are drawn on. If it names the processor instead of your card:

- **NVIDIA:** the server needs NVIDIA's driver and the
  [NVIDIA Container Toolkit](https://docs.nvidia.com/datacenter/cloud-native/container-toolkit/latest/install-guide.html).
  Without the toolkit, the stack won't start at all.
- **Intel and AMD:** `/dev/dri` has to exist on the server. In a virtual machine, the card has to be
  passed through to it first.

Under that line, **Graphics cards the server found** lists each one and what became of it.

With more than one card, a separate card is used before Intel graphics built into the processor. The
surest way to use an AMD card beside Intel graphics is to pass in that card alone. Find it on the
server, where `0x1002` is AMD, `0x8086` Intel and `0x10de` NVIDIA:

```bash
for d in /sys/class/drm/renderD*; do echo "/dev/dri/${d##*/} $(cat $d/device/vendor)"; done
```

Then set `RENDER_DEVICE` to that device, such as `/dev/dri/renderD129`. The number can change after a
reboot or a hardware change. If the AMD card isn't in the list on TrueNAS, it's probably reserved for
virtual machines: remove it from **System > Advanced Settings > Isolated GPU Devices** and reboot.

The card draws the games. Compressing the video is done on the processor.

### Settings

All optional, under **Environment variables** in Portainer:

| Name | Default | |
|---|---|---|
| `PORT` | `8064` | Port the page is on |
| `STREAM_PORT` | `8065` | Port for the video, UDP and TCP |
| `PUBLIC_IP` | | The server's address as players' devices see it. Only needed if the page loads but the video doesn't |
| `RENDER_DEVICE` | all | With `docker-compose.intel-amd.yml`: the one card to pass in, such as `/dev/dri/renderD129` |
| `GPU` | | Which of the cards passed in to use: `amd`, `nvidia`, `intel`, a device, or `off` for the processor |
| `RESOLUTION` | `960x720` | `320x240`, `640x480`, `960x720`, `1280x960` or `1440x1080`. Without a graphics card it's `640x480` |
| `VIDEO_KBPS` | `8000` | Most video data per player, in kilobits a second. It goes lower by itself on a bad connection |
| `MAX_GAMES` | `4` | Games running at once, paused ones included |
| `MAX_ROM_STORAGE_MB` | `8192` | Space for kept ROMs |
| `MAX_STORAGE_MB` | `1024` | Space for saves |

### Coming from the version that ran in the browser

Use the same stack name and keep the `n64-saves` volume. Saves and save states from that version work
in this one.

## Saves

Each browser makes up its own **save code**, shown on the front page. Enter the same code on another
device to use the same saves, and to carry on with a game that's still running. You can also type a
code of your own, 6 characters or more.

- Saves belong to the ROM's contents, so renaming, zipping or converting the file (.z64, .n64, .v64)
  makes no difference. A different version or region of a game has its own saves.
- When you leave without closing a game, it's paused and waits 15 minutes, then it's saved and closed.
  Progress since the last time you saved is lost at that point, as if you'd switched the console off.
- To back up, copy the `n64-saves` volume. It also holds the kept ROMs.

## Who can do what

There are no accounts. Anyone who can open the page can play and delete the kept ROMs, add new ones,
and use the server's graphics card. The save code is all that protects a player's saves. That suits a
home network. Don't put the page on the open internet without something in front that asks for a
password. That would also share the kept ROMs with strangers.

## If something's wrong

- **The page loads but the game says it can't connect:** port 8065 isn't getting through. Check the
  server's firewall. If the page is behind a reverse proxy, the video doesn't go through it: open port
  8065 to the server itself, and set `PUBLIC_IP` if the two have different addresses.
- **Buttons feel slow:** the menu shows the time to the server and back. Use a cable or 5 GHz wifi, and
  turn on game mode on a TV.
- **A gamepad isn't found:** some browsers only allow them on HTTPS pages.

## Working on it

```bash
(cd server && go test ./...)                     # ROM files, saves, the API and connections
sh test/rom/build.sh                             # makes a small test ROM; needs gcc-mips-linux-gnu
node test/play.js http://<address>:8064          # plays it in a real browser; needs Playwright
```

- `player/` is a C program that runs one game: it loads the emulator core, draws through EGL, and
  compresses picture and sound.
- `server/` is the Go program that starts players, keeps ROMs and saves, and connects browsers over WebRTC.
- `web/` is the page, in plain JavaScript with no build step.

## Licences

The image contains the [Mupen64Plus-Next](https://github.com/libretro/mupen64plus-libretro-nx) core
(GPL-2.0). If you pass the image on to others, its terms apply. No games are included; use ROMs of
games you own.
