# N64 in the browser

A web page where you choose an N64 ROM and play it. The emulator runs in your browser; the server
only hands out the page and keeps save files. It's one 7 MB container with no database.

- **ROMs stay on your device.** The page opens the file itself. There's no upload for ROMs, and the
  server refuses anything that isn't a small compressed save.
- **Saves are kept on the server**, in a Docker volume. Save inside the game as usual and it's copied
  within a few seconds. There are four save states per game too.
- **Nothing comes from other sites.** The emulator is part of the image, and the page is blocked from
  contacting any other server.

## Deploy with Portainer

1. **Stacks > Add stack**, name it `n64`, and choose **Repository**.
2. Fill in:
   - Repository URL: `https://github.com/chriswelland-svg/n64-web`
   - Repository reference: `refs/heads/main`
   - Compose path: `docker-compose.yml`
   - While this repository is private, turn on **Authentication**: your GitHub username, and as the
     password a [fine-grained token](https://github.com/settings/personal-access-tokens/new) for this
     repository only, with **Contents: Read-only**.
3. Optional, under **Environment variables**:

   | Name | Default | |
   |---|---|---|
   | `PORT` | `8064` | Port the page is on |
   | `MAX_STORAGE_MB` | `1024` | New saves are refused once all saves together take this much space |

4. **Deploy the stack**, then open `http://<your server>:8064`.

The first deployment builds the image, so the server needs internet access and BuildKit (standard
since Docker 23). Without Portainer: `docker compose up -d --build` in a copy of this repository.

## Saves

Each browser makes up its own **save code**, shown on the front page. Enter the same code in another
browser to carry on with the same saves there. You can also type a code of your own, 6 characters or more.

The code is the only thing protecting your saves: there are no accounts or passwords. If the page can
be reached from the internet, use long codes, and put it behind a reverse proxy with HTTPS. Anyone
who can open the page can store saves, up to `MAX_STORAGE_MB`.

- Saves belong to the ROM's contents, so renaming, zipping or converting the file (.z64, .n64, .v64)
  makes no difference. A different version or region of a game has its own saves.
- If the server can't be reached, the save stays in the browser and is sent when the connection's
  back, or the next time you open that ROM there.
- **Saves > Download** gives you a game's save as a file. To use one, choose **Use a save file…** before
  you press Play.
- If you play the same game in two browsers at once, you're asked which save to keep.
- To back up, copy the `n64-saves` volume. Removing the volume deletes everyone's saves.

## Good to know

- Emulating an N64 is demanding. Use a recent computer or phone; some games run slowly or have
  graphics glitches. The gear icon under the game has settings that can help.
- The restart button under the game resets it the way the console's reset button does, and now and
  then a game crashes on it. Press it again, or **Exit** and reopen the ROM. Your saves aren't affected.
- Some browsers only allow gamepads on HTTPS pages. If yours isn't found, that's the first thing to check.

## Working on it

```bash
(cd server && go test ./...)   # saves API
node --test web/rom.test.mjs   # opening ROMs (Node 22 or newer)
```

`server/` is Go with no dependencies. `web/` is plain JavaScript with no build step. The Dockerfile
downloads the emulator from npm and checks it against fixed checksums.

## Licences

The image contains [EmulatorJS](https://github.com/EmulatorJS/EmulatorJS) (GPL-3.0) and the
[Mupen64Plus-Next](https://github.com/EmulatorJS/mupen64plus-libretro-nx) core (GPL-2.0). If you
pass the image on to others, their terms apply. No games are included; use ROMs of games you own.
