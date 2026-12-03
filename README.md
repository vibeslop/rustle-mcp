# Rustle

[![CI](https://github.com/vibeslop/rustle-mcp/actions/workflows/ci.yml/badge.svg)](https://github.com/vibeslop/rustle-mcp/actions/workflows/ci.yml)

Rustle is an MCP server that lets AI agents watch videos from YouTube, web pages, media URLs, and local files. It runs locally alongside Claude Code, Codex, Cursor, and Antigravity.

A transcript misses everything on screen: code, UI, slides, and bug recordings. Pasting screenshots misses what is said and wastes context tokens. Rustle gives the agent both together. It sends labeled contact sheets of frames followed by what is said during each frame. Consecutive near-identical frames share one cell. Every image is sized for model vision limits. For small text or UI, the agent can inspect a single lossless frame and crop in.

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

The install script runs `rustle-mcp setup`. It asks which of Claude Code, Codex, Cursor, and Antigravity to add Rustle to. Frames need `ffmpeg`. Transcripts and search work without it.

To run Rustle on a server over HTTP instead of locally, see [Hosting](docs/hosting.md).

## Tools

`watch_video` watches at a frame per second with every spoken word, two minutes per call. It can also return an overview with a speech digest, or only the moments that match a query.

`inspect_frame` returns one lossless frame at a timestamp. Adding a crop shows small text, code, or UI at full detail for no extra tokens. Small regions are enlarged up to 4x.

`find_videos` searches YouTube, lists a channel, or lists the videos on a web page or in a local folder.

## Example prompts

> Watch `./bug-repro.mp4` and tell me what breaks in the UI right before the error appears.

> In `<youtube-url>`, find where they set up the worker pool and inspect the config file they show on screen.

> Search YouTube for recent talks on Go memory profiling, skim the top results, and summarize the changes they show in slides.

> Watch this cooking video and write down the recipe, with the amounts and oven temperature shown on screen.

> Find a beginner yoga routine on YouTube under 20 minutes and list each pose with the time it starts.

## Privacy

Rustle requires no API key, has no telemetry, and calls no inference API. Your agent's own model does the watching. Rustle contacts only the sources your agent asks for, plus YouTube's visitor id.

## Updating

Run `rustle-mcp update` to install the latest release. It checks the download against the release's checksums. Rustle never updates on its own. [CHANGELOG.md](CHANGELOG.md) says what changed.

## Documentation

[Hosting](docs/hosting.md) covers running Rustle over HTTP on a server. [Configuration](docs/configuration.md) lists optional environment variables.

## Contributing and license

Contributions are welcome. See [CONTRIBUTING.md](CONTRIBUTING.md).

Licensed under the [MIT](LICENSE) license.
