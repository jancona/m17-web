# Screenshots for the documentation

Takes the screenshots on [cygnet17.org](https://cygnet17.org) from a simulated hotspot (`m17-web -dev`), with made-up stations and messages, so nothing in them is anyone's. Take them again when the pages they show change.

From this folder, with Go and Chrome, Chromium or Brave installed:

```bash
go run . -out /path/to/cygnet17/docs/assets/screenshots
```

`-browser` names the browser's program if it isn't found by itself. Then make the files smaller, for example with `pngquant --force --ext .png *.png` in that folder, and look at them before committing. The dashboard's map comes from OpenStreetMap, so this needs the internet.

It's a Go module of its own, so m17-web doesn't depend on the browser and MQTT broker libraries it uses.
