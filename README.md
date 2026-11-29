# Luuna Stream Relay Demo

This branch is the published demo of [Luuna Stream Relay](https://github.com/LuunaVR/Luuna-Stream-Relay). It is not the project: the code, documentation and releases are on the `main` branch.

The demo is the real dashboard and OBS dock running against a small simulation (`assets/mock.js`) instead of a relay. Every name, key and address in it is made up, and nothing in it connects to OBS, a server or Twitch.

## Rebuilding

The dashboard files are copied from the `main` branch, so they are never edited here. To refresh them, check out `main` next to this branch and run:

```
sh build.sh <path to internal/control/web in main>
```

`build.sh` copies the files and makes three small changes so they work from a sub-path. They are listed at the top of the script. `assets/mock.js` is written by hand and is not overwritten.

## License

GNU Affero General Public License, version 3, like the rest of the project. See [LICENSE](LICENSE).
