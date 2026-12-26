# Rustle

[![CI](https://github.com/vibeslop/rustle-mcp/actions/workflows/ci.yml/badge.svg)](https://github.com/vibeslop/rustle-mcp/actions/workflows/ci.yml)

Rustle is an MCP server that lets AI agents watch videos and listen to audio from YouTube, web pages, media URLs and local files. It runs alongside Claude Code, Codex, Cursor and Antigravity.

Rustle puts speech and sounds under labelled frames so your agent can connect what it hears to what happens on screen. Consecutive near-identical frames share one cell. For small text or UI, the agent can inspect a single lossless frame and crop in.

Rustle includes its decoders and sound models. You don't need ffmpeg or a separate model download.

## Install

On macOS and Linux:

```sh
curl -fsSL https://raw.githubusercontent.com/vibeslop/rustle-mcp/main/install.sh | sh
```

On Windows, in PowerShell:

```powershell
irm https://raw.githubusercontent.com/vibeslop/rustle-mcp/main/install.ps1 | iex
```

Anywhere else, with Go installed:

```sh
go run github.com/vibeslop/rustle-mcp/v2@latest setup
```

The install script runs `rustle-mcp setup`. It asks which of Claude Code, Codex, Cursor, and Antigravity to add Rustle to.

To run Rustle on a server over HTTP instead of locally, see [Hosting](docs/hosting.md).

## Tools

`watch_video` returns a frame per second for up to two minutes by default. It can also give an overview, read just the speech or find moments that match a word or sound. Audio files work too.

Rustle uses captions when available. Without them, it can write speech roughly as it sounds. A `?` marks an uncertain sound label. If Rustle can't name a sound, it may describe its pitch or point out where it repeats.

`inspect_frame` returns one lossless frame at a timestamp. Adding a crop shows small text, code, or UI at full detail for no extra tokens. Small regions are enlarged up to 4x.

`find_videos` searches YouTube, lists a channel, or lists the videos on a web page or in a local folder.

## Example prompts

> Watch `./bug-repro.mp4` and tell me what breaks in the UI right before the error appears.

> In `<youtube-url>`, find where they set up the worker pool and inspect the config file they show on screen.

> Search YouTube for recent talks on Go memory profiling, skim the top results, and summarize the changes they show in slides.

> Watch this cooking video and write down the recipe, with the amounts and oven temperature shown on screen.

> Listen to `./recording.wav`. When does the clicking start, and does it repeat at regular intervals?

## Privacy

Rustle has no telemetry and needs no API key. It decodes media and runs its sound models on the machine running Rustle. Your agent receives the results and may send them to its model provider.

Rustle contacts the sources your agent requests. By default it also fetches a YouTube visitor ID at startup. Set `RUSTLE_PREFETCH=0` to skip that request. Local Cloudflare WARP is opt-in. Set `RUSTLE_WARP=1` to let Rustle register a device and retry through Cloudflare if YouTube refuses your connection. See [Configuration](docs/configuration.md) for hosted defaults and proxy settings.

## Updating

Run `rustle-mcp update` to install the latest release. It checks the download against the release's checksums. Rustle never updates on its own. [CHANGELOG.md](CHANGELOG.md) says what changed.

## Documentation

[Hosting](docs/hosting.md) covers running Rustle over HTTP on a server. [Configuration](docs/configuration.md) lists optional environment variables.

## Contributing and license

Contributions are welcome. See [CONTRIBUTING.md](CONTRIBUTING.md).

Licensed under the [MIT](LICENSE) license.
