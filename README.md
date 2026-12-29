# Sync OtuTom

**The same folders on your phone, tablet, computer and server. Straight between them, without a cloud.**

Website and downloads: **https://sync.otutom.com** · Author: [OtuTom](https://otutom.com) · [Česky](README.cs.md)

The app is new and still being tested. Start with a test folder and keep important files backed up elsewhere.

<p><img src="docs/obr/en-1.webp" width="240" alt="Overview"> <img src="docs/obr/en-2.webp" width="240" alt="Asks before a mass deletion"> <img src="docs/obr/en-3.webp" width="240" alt="Devices and network drives"></p>

An honest [comparison with Syncthing and Resilio Sync](https://sync.otutom.com/compare/) is on the website. The pictures use sample data.

## Why
- **No cloud, no account, no ads.** Files travel encrypted (TLS 1.3) only between devices you have paired.
- **Works without the internet.** Shared Wi‑Fi, a cable or a phone hotspot is enough. Away from home it can use Tailscale, and between two Android devices Bluetooth.
- **Nothing is silently overwritten.** When a file changes in two places, both versions stay. Deleted and replaced files wait in the trash.
- **Folders may overlap.** You can sync a whole folder with one device and only its subfolder with another.
- **Runs on a server.** On Linux it is a user service, on Windows it can run before anyone signs in. You control it in a browser.
- **Control one device from another.** Save the address and password of a server in the app on your phone or computer and set up its folders from there.
- **Also with storage that cannot run the app:** SFTP, SMB, WebDAV, FTPS and FTP.
- **Updates.** New versions are signed, downloaded in advance and passed on to paired devices. On Linux they can install themselves and go back if the new version does not start.

## Install
- **Android 11+:** download the `.apk` and allow access to files.
- **Windows 10 and 11:** run the downloaded `.exe`.
- **Linux (x86-64, ARM64):** `curl -fsSL https://sync.otutom.com/instalace.sh | bash`. No administrator rights needed. To control it from other devices, set a password with `sync-otutom -pristup`.

Checksums and signatures are on the [website](https://sync.otutom.com/download/).

## Code
- `internal/` core in Go, `cmd/sync-otutom` the program for Windows and Linux, `mobile` + `android/` the Android app, `web/` the website.
- Tests: `go test ./...`
- [Architecture](docs/ARCHITEKTURA.md) (in Czech). Comments in the code are in Czech too.

## Licence
Open source under the [Apache License 2.0](LICENSE). You may use, change and share it, also commercially. If you distribute it or something based on it,
keep the [NOTICE](NOTICE) file, which names the author and the website https://sync.otutom.com. Parts in `third_party/` have their own licences.
