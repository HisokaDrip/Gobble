<p align="center"><img src="docs/logo.png" width="120" alt="Gobble logo: a zipped box with a bite taken out of it"></p>

<h1 align="center">Gobble</h1>

<p align="center"><b>Extract big .zip and .rar archives without needing double the space.</b><br>
Gobble deletes each part of the archive as soon as the files inside it are safely extracted.</p>

<p align="center"><img src="docs/screenshots/plan.png" width="760" alt="Space check: a normal extract needs 2.9 GB but the drive has 2.3 GB free; Gobble needs about 1.5 GB, so it fits"></p>

## The problem

You download a 50 GB game archive. It unpacks to 70 GB. You have 80 GB free before the download, so 30 GB after it. A normal extractor needs room for the archive **and** everything inside it (50 + 70 = 120 GB), so it fails, even though the files alone would fit.

Gobble needs roughly *extracted size minus archive size*, plus whatever the biggest file needs while it's being written. In this example that's about **20 GB**, so it fits in the 30 GB you have.

## How it works

1. **Space check.** Before doing anything, Gobble works out exactly how much free space it needs and tells you whether it fits.
2. **Check pass (recommended).** It decodes the whole archive once without writing anything, so a damaged download or wrong password is caught while the archive is still complete.
3. **Extract and eat.** Each file is written, checksum-verified (CRC32 / BLAKE2 / AES-HMAC) and flushed to disk. Only then is the part of the archive it came from freed:
   - On **NTFS** (normal Windows drives), that range of the archive file is deallocated in place (`FSCTL_SET_ZERO_DATA` on a sparse file), so any part can be freed in any order.
   - On **FAT32/exFAT** (USB drives), the archive is processed from the end and cut shorter as it goes.
   - For **multi-part rar** archives, each finished `.partN.rar` is deleted; on NTFS the part being read is also freed behind the read position.
4. **Resume.** Zip jobs keep a small journal next to the archive (`Game.zip.gobble`). If the PC crashes or you stop, open the same archive again and Gobble carries on, even after the zip's own index has been freed.

| | |
|---|---|
| ![Home](docs/screenshots/home.png) | ![Extracting](docs/screenshots/progress.png) |
| ![Space check](docs/screenshots/plan.png) | ![Done](docs/screenshots/done.png) |

## Download

Get **Gobble.exe** from [Releases](../../releases). There's nothing to install: double-click it, then choose an archive or drag one onto the window. You can also right-click an archive and use *Open with → Gobble*.

## Features

- **Zip:** Store, Deflate, Deflate64, BZip2, LZMA, XZ and Zstandard; zip64; ZipCrypto and AES-256 passwords; self-extractor stubs.
- **Rar:** RAR 2.9 to 5, solid archives, multi-part (`.part1.rar` or `.r00`), encrypted files and encrypted file names.
- **Space check** comparing your free space, what a normal extractor needs, and what Gobble needs.
- **Live view:** archive shrinking, files growing, free space over time, speed and time left.
- **Pause, stop and resume.** Files that are already finished are never touched again.
- **Safe paths:** names that try to escape the output folder (`..\..\`), links and reserved Windows names are handled.
- **Screen-reader friendly:**
  - Every control is labelled.
  - Focus moves to the heading of each new screen.
  - Progress is announced every 10%.
  - A *Read progress* button speaks a full status.
  - Ctrl+O opens a file.
  - Sounds play when a job finishes or fails (can be switched off).
- **Command line:** `gobble-cli.exe extract Game.zip -o D:\Games\Game` (see `gobble-cli.exe` with no arguments).

## Good to know

- Eaten parts of the archive are **permanently deleted**, not sent to the Recycle Bin. That's the whole point: the Recycle Bin wouldn't free any space.
- Keep the PC on while a **rar** is being eaten. A rar can only be read front to back, so an interrupted rar job can't be resumed (the files finished so far stay). Zip jobs always resume.
- If a single file inside the zip is bigger than your free space, Gobble can free that file's compressed data while writing it, but only if you allow it, because an interruption during that file would lose it.
- Not supported: 7z, split zips (`.z01` / `.zip.001`), RAR 1.5 and RAR 2.0 encryption.

## How it's tested

GitHub Actions runs everything on real Windows:

- Unit tests on NTFS.
- WinRAR-made archives: rar5, solid, multi-part and encrypted.
- Real disk tests: Gobble creates small 1 GB NTFS and exFAT virtual disks, fills each with an archive that is too big to extract normally, then checks that every extracted file matches byte for byte.
- Speed: the same 1.5 GB archives are extracted by Gobble, WinRAR and 7-Zip, and Gobble's output is checked against the original files.

The engine tests also simulate a nearly full drive and fail if peak usage ever exceeds the limit. They cover:
- crashes and resuming
- damaged archives (the archive must be left untouched)
- every compression method

## Building

Go 1.24, no CGO, no Node build step (the UI is plain HTML/CSS/JS in `frontend/dist`).

```
go run ./tools/genres                     # icon + version info (already committed)
go build -tags desktop,production -ldflags "-s -w -H windowsgui" -o Gobble.exe .
go build -o gobble-cli.exe ./cmd/gobble-cli
go test ./internal/...
```

`go run ./cmd/devserver` serves the UI in a normal browser for development.

## License

MIT. The Deflate64 decoder in `internal/deflate64` is adapted from Go's `compress/flate` (BSD license, included). RAR decoding uses a copy of [rardecode](https://github.com/nwaples/rardecode) (BSD-2-Clause) in `third_party/rardecode`, changed to decode RAR5 faster (see `GOBBLE.md` there).
