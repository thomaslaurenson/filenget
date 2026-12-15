# filenget

![Release Build](https://img.shields.io/github/actions/workflow/status/thomaslaurenson/filenget/tag.yml?style=flat&label=release&logo=github) ![Main Build](https://img.shields.io/github/actions/workflow/status/thomaslaurenson/filenget/main.yml?style=flat&label=main&logo=github)

![Release Version](https://img.shields.io/github/v/release/thomaslaurenson/filenget?style=flat&logo=github) ![Release downloads](https://img.shields.io/github/downloads/thomaslaurenson/filenget/total?style=flat&label=downloads&logo=github)

![Go Version](https://img.shields.io/github/go-mod/go-version/thomaslaurenson/filenget?style=flat&logo=go) ![Code Coverage](https://img.shields.io/badge/Coverage-92.1%25-blue?style=flat&logo=go)

Download and decrypt the files behind a Filen public share link from the command line, so build scripts and CI can fetch shared files with no Filen account

## Overview

Filen shares are end-to-end encrypted, and the key lives in the link's URL fragment, which a browser never sends. So `curl` on a share link retrieves Filen's web app rather than the file. filenget does what that app does. It asks Filen's public-link API where the file is, decrypts the metadata with the key from the link, then fetches and decrypts the file.

filenget is released for Linux, macOS and Windows. It reads every shape of link Filen's apps write, for a file or a folder, with the version 2 metadata the links in circulation use. Password-protected links and version 3 metadata are not supported, and filenget rejects them by name rather than guessing.

## Installation

filenget is a single binary. Download one from the [releases page](https://github.com/thomaslaurenson/filenget/releases), or use the installer script:

```sh
curl -fsSL https://github.com/thomaslaurenson/filenget/releases/latest/download/install.sh | bash
```

On Windows, use the PowerShell installer script:

```powershell
irm https://github.com/thomaslaurenson/filenget/releases/latest/download/install.ps1 | iex
```

You can also install with Go:

```sh
go install github.com/thomaslaurenson/filenget@latest
```

To build from a clone, which needs the Go version named in `go.mod`, run `make build`. It writes the binary to `dist/filenget`.

## Usage

### Fetch a share

Use this to fetch everything behind a link into a directory. A folder link recreates its subfolders beneath the directory, and each file gets one line:

```console
$ filenget testdata https://drive.filen.io/f/<uuid>#<key>
[*] hello.txt: fetching 31 bytes in 1 chunk(s)
[*] chunks.bin: fetching 3145728 bytes in 3 chunk(s)
[*] sub/world.txt: fetching 31 bytes in 1 chunk(s)
```

Paste the whole link from Filen, including the key after `#` or `%23`. An empty subfolder is not created. A link whose owner has turned downloads off is refused, as Filen's own apps refuse it.

### Fetch it again

Run the same command again to pick up whatever an earlier run did not reach. A file already there is left alone:

```console
$ filenget testdata https://drive.filen.io/f/<uuid>#<key>
[*] hello.txt: already present
[*] chunks.bin: already present
[*] sub/world.txt: already present
```

filenget writes each file to a `.part` file, and renames it only once every chunk has arrived and the size matches the share. A file interrupted part-way through is fetched again from the start. A file at the destination whose size differs from the shared one is reported as a failure, not replaced.

### Fetch in a script

Progress goes to stderr and stdout stays empty, so a script can rely on the exit code alone. filenget attempts every link and file, reports the failures together, and exits with 1 if any failed. Interrupted with Ctrl-C, it exits with 130 and no message:

```sh
# Fetch a single file
filenget testdata https://app.filen.io/#/d/<uuid>%23<key>

# Fetch several links into the same directory, stopping the script if any file fails
filenget testdata https://app.filen.io/#/f/<uuid>%23<key> https://app.filen.io/#/d/<uuid>%23<key> || exit 1
```

Chunks are fetched several at a time, and a request lost to a dropped connection or a server error is retried.

### When the key is wrong

A key that is wrong, or cut short, fails before anything is written:

```console
$ filenget testdata https://drive.filen.io/f/<uuid>#<wrong-key>
[!] folder link "<uuid>": decrypt: cipher: message authentication failed
```

Copy the whole link again from Filen.

Run `filenget --help` for every command and flag.

## Development

filenget needs the Go version named in `go.mod`. `make help` lists every target. Before you push, run everything CI runs:

```sh
make ci
```

`make test_integration` also runs the tests against Filen's live public-link API, which CI never does. They are skipped unless `FILENGET_TEST_NETWORK` is set to any value.

## Credits

The decryption follows Filen's open-source SDK, `filen-sdk-rs/src/crypto/v2.rs` in [FilenCloudDienste/filen-rs](https://github.com/FilenCloudDienste/filen-rs). The metadata is decrypted with AES-256-GCM under a key stretched by PBKDF2-SHA512, and each chunk with AES-256-GCM under the file's own key.

## Disclaimer

filenget is an independent project. It is not affiliated with, authorised by or endorsed by Filen.
