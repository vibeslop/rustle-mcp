# Rustle

[![CI](https://github.com/vibeslop/rustle-mcp/actions/workflows/ci.yml/badge.svg)](https://github.com/vibeslop/rustle-mcp/actions/workflows/ci.yml)

Rustle is an MCP server that lets AI agents watch videos and listen to audio from YouTube, web pages, media URLs, and local files.

> In `./demo.mp4`, what changed on screen when the alert sounded? Zoom in on the error message.

> Listen to `./recording.wav`. How often does the double beep repeat? Is one missing?

Rustle lines up speech and sounds with timestamped frames. Your agent can search for a phrase or a sound, then inspect the frame at that moment. With audio alone, Rustle can mark speaker changes and point out repeated sounds even when it can’t name them.

One binary includes the decoders and sound models. You don’t need FFmpeg, an API key, or a separate model download.

## Install

### macOS and Linux

```sh
curl -fsSL https://raw.githubusercontent.com/vibeslop/rustle-mcp/main/install.sh | sh
```

### Windows PowerShell

```powershell
irm https://raw.githubusercontent.com/vibeslop/rustle-mcp/main/install.ps1 | iex
```

### With Go

```sh
go run github.com/vibeslop/rustle-mcp/v2@latest setup
```

The installer runs `rustle-mcp setup`. Choose Claude Code, Codex, Cursor, or Antigravity. For another MCP client, run `rustle-mcp setup json` to print the configuration.

If your agent can’t start a local program, [run Rustle over HTTP](docs/hosting.md).

## Tools

### `watch_video`

Pass a video or audio file, a URL, or a YouTube ID as `source`. By default, Rustle samples one frame per second for up to two minutes of video. Nearly identical consecutive frames share a label. Audio files return timestamped text without pictures.

- For an overview, set `frames` to the number of frames you want across the recording.
- To search speech and sound labels, set `query` to a word or phrase. Use `bell|alarm` to find either. For sound searches, use spans of up to ten minutes.
- For speech alone, set `frames=0`. Add `detail=full` to keep the full transcript instead of a digest.

Rustle reads captions when available. Without captions, it can write speech roughly as it sounds. A `?` marks an uncertain sound label. Labels such as `[voice B]` distinguish speakers within a recording.

### `inspect_frame`

Pass `source` and `at_seconds` to see one frame. Use `crop` to read small text or inspect part of the screen. Rustle can enlarge a small crop up to 4×. It returns PNG by default and switches to high-quality JPEG for large images.

### `find_videos`

Search YouTube, list a channel’s videos, or find videos embedded in a web page. Pass a local folder as `url` to list video and audio files, newest first.

## Privacy

Rustle decodes media and runs its models on the machine running the server. It has no telemetry. Your agent receives the results and may send them to its model provider.

Rustle contacts the sources your agent requests. By default, it also fetches a YouTube visitor ID at startup. Set `RUSTLE_PREFETCH=0` to skip that request.

On your computer, set `RUSTLE_WARP=1` to let Rustle register a Cloudflare WARP device and retry blocked YouTube requests through it. Hosted servers use WARP by default. See [Configuration](docs/configuration.md) for network, cache, and speech settings.

## Update

Run `rustle-mcp update`, then restart the server in your client. Rustle checks the download against the release checksums and updates only when you ask. See the [changelog](CHANGELOG.md) for what changed.

## Contributing and licenses

See [Contributing](CONTRIBUTING.md) to build and test Rustle.

Rustle’s code uses the [MIT license](LICENSE). See [sound model credits and licenses](internal/hearing/weights/README.md) or run `rustle-mcp --licenses` for the bundled notices.
