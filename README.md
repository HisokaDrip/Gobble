<p align="center"><img src="docs/logo.png" width="120" alt="Gobble logo: a zipped box with a bite taken out of it"></p>

<h1 align="center">Gobble</h1>

<p align="center"><b>Unzip big .zip and .rar files, even when your disk is almost full.</b></p>

<p align="center"><img src="docs/screenshots/plan.png" width="760" alt="Space check: a normal extract needs 2.9 GB but the drive has 2.3 GB free; Gobble needs about 1.5 GB, so it fits"></p>

## The problem

You download a 50 GB game. It unzips to 70 GB.
A normal app needs space for both: 50 + 70 = 120 GB.
If you don't have that much free space, it fails.

## How Gobble works

Gobble eats the archive while it unzips it.

1. It takes one file out of the archive.
2. It saves the file and checks that it is correct.
3. It writes "done" in a small notebook.
4. It deletes that part of the archive.

So the archive gets smaller while your files get bigger.
At the end, only your files are left.
You only need a little free space, not double.

If your PC turns off in the middle, open the same zip again. Gobble reads its notebook and carries on.

## How to use it

1. Download **Gobble.exe** from [Releases](../../releases). No install needed.
2. Open it. Drag your .zip or .rar onto the window, or press **Ctrl+O**.
3. Gobble checks your free space and tells you if it fits.
4. Choose where to put the files, or keep the folder it suggests.
5. Press **Gobble it**.

The bar goes to 100% two times:
- **Step 1** checks the whole archive. Nothing is deleted yet.
- **Step 2** unzips it and eats the archive.

Want to keep the archive? Turn off **Eat the archive**.

Works with a screen reader. Press **Read progress** any time to hear how far it is.

| | |
|---|---|
| ![Home](docs/screenshots/home.png) | ![Extracting](docs/screenshots/progress.png) |
| ![Space check](docs/screenshots/plan.png) | ![Done](docs/screenshots/done.png) |

Works with .zip and .rar (also .rar files split into parts). Not .7z yet.

## Problems I faced

- **Deleting part of a file.** Windows can only free space when you delete a whole file. I used a special Windows feature (sparse files) that frees the middle of a file.
- **USB drives are different.** They don't have that feature. So on USB drives Gobble starts from the end of the archive and cuts it shorter. Windows didn't give the space back until the file was closed, so I had to tell it the new size myself.
- **"Disk full" by mistake.** Windows sometimes said the disk was full right after space was freed. Now Gobble waits a moment and tries again.
- **Not losing files.** If the PC crashes, no file should be lost. So Gobble always saves the file first and only then deletes that part of the archive.
- **The zip's list of files gets eaten too.** It sits at the end of the zip. Gobble saves its own copy first, so it can still carry on after a crash.
- **RAR can't carry on after a crash.** RAR must be read from start to end in one go. That's why Gobble checks the whole archive first.
- **Speed.** My first version unzipped RAR 6 times slower than WinRAR. I measured where the time went and made it about 3 times faster.
- **Testing on real Windows.** Every change is tested on GitHub's Windows machines. They make small 1 GB drives that are too small for a normal app, and Gobble must still work.

## Credits

MIT license. RAR support uses a changed copy of [rardecode](https://github.com/nwaples/rardecode) (BSD-2-Clause). The Deflate64 code is based on Go's `compress/flate` (BSD).
