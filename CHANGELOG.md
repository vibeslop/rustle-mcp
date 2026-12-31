# Changelog

What changed in each release. "Tool changes" lists what agents see: tools, their arguments and their descriptions. Releases before v1.2.0 are on the [releases page](https://github.com/vibeslop/rustle-mcp/releases).

## v2.1.2

### Tool changes

- No changes to tool names, arguments, or descriptions.

### Other changes

- `watch_video` now picks up quiet speech that Rustle used to miss, even after a loud intro. Rustle raises the volume of quiet passages only for built-in transcription. Loudness measurements and speaker detection still use the original audio.
- Rustle refreshes cached phonetic transcripts the next time you request them. You don’t need to clear the cache.

## v2.1.1

### Tool changes

- `watch_video` and its `frames`, `detail`, and `query` descriptions explain how to include sounds, request speech alone, and find frames that match a word or sound.
- `find_videos` now mentions both audio and video files in local folders.
- `inspect_frame` and its `detail` description give the default and full-resolution image size limits.
- The server instructions explain the ten-minute limit for sound labels and the `?` marker for uncertain labels.
- The tool names and arguments are unchanged.

### Other changes

- Updated the CLI help, MCP package description, and guides for local and hosted use.

## v2.1.0

### Tool changes

- `watch_video` now places sounds alongside speech and frames. It can mark changes of speaker, describe unnamed sounds and point out repeats within a recording. Its description now gives the default frame rate and duration.
- `watch_video.query` searches for sounds as well as speech. Its description explains how to search for either of two terms.
- The server instructions now cover audio files, sound labels and speech-only calls with `frames=0`.
- The three tool names and all argument names are unchanged.

### Other changes

- Rustle decodes video and audio itself. You can remove `RUSTLE_FFMPEG`, `RUSTLE_FFPROBE`, `RUSTLE_WARM` and `RUSTLE_TIMEOUT` from existing configurations.
- When captions are missing, Rustle can write speech phonetically. Set `RUSTLE_SPEECH=0` to disable the built-in speech model. A configured whisper.cpp installation still takes precedence.
- Set `RUSTLE_WARP=1` to let local Rustle retry blocked YouTube requests through Cloudflare WARP. Hosted servers use WARP by default and no longer need wireproxy.
- Run `rustle-mcp --licenses` to read the third-party notices. Release archives and MCP bundles also include them in `LICENSE`.

## v2.0.0

### Tool changes

- `watch_video`: removed `listen`. A call that still passes it gets its frames and speech, with the note "ignored unknown arguments: listen".
- `find_videos`: `limit` goes up to 100, from 25. `channel`'s description says not to guess a handle.
- `watch_video`: `frames`, `fps`, `crop`, `detail` and `language` have shorter descriptions. `detail` now names its values: digest (key sentences), full or none.
- `inspect_frame`: `crop` has a shorter description.
- The server instructions no longer mention listen or use semicolons.
- The server advertises `tools.listChanged` as false, since the tool list never changes.

### Other changes

- The Go module is now `github.com/vibeslop/rustle-mcp/v2`. Install it with `go run github.com/vibeslop/rustle-mcp/v2@latest setup`.
- `rustle-mcp update` replaces the binary with the latest release, or the version given, after checking its checksum.
- `rustle-mcp setup` adds Rustle to Antigravity.
- Times like "6:50" are read as seconds. `inspect_frame` accepts `start_seconds`, `time` and `timestamp` for `at_seconds`. `detail` accepts "key sentences" and "every word". Each comes with a note.
- An `fps` under 0.2 gives an overview at that spacing instead of failing.
- Screen recordings and other variable-rate video are sampled at their peak frame rate, so a short recording no longer shows a single frame.
- A malformed or truncated YouTube id gets an error that says so.
- `find_videos` tops up a short search with looser matches, follows results past the first page, and points to bigger channels when a handle looks wrong.
- A note names the language to pass when human captions exist in another language.
- Eight parallel 120-frame overviews of YouTube videos take 7.5 to 8.7 s instead of 12.3 to 13.8 s.
- Results no longer depend on the client's name.
- Releases include an MCP bundle per platform, `server.json` for the MCP Registry, and provenance attestations (`gh attestation verify`).
- The Vercel CLI, Docker images and GitHub Actions are pinned to exact versions.

## v1.2.0

### Tool changes

- Removed `read_transcript`. `watch_video` reads speech now: `detail`, `query` and `language` moved to it.
- Removed `listen_video`. `watch_video` took its sound as `listen`.
- `watch_video`: removed `include_audio`.
- `watch_video`: watches by default, a frame a second and every word, two minutes a call from `start_seconds`. Its description says so.
- `watch_video`: `frames` now asks for an overview of 0 to 120 frames with the key sentences. It was 1 to 48, default 12.
- `watch_video`: `fps` defaults to 1. It was off unless given.
- `watch_video`: added `detail` (digest, full or none), `query`, `language` and `listen`.
- The server instructions describe the three tools: `watch_video`, `inspect_frame` and `find_videos`.

### Other changes

- Each contact sheet is followed by what is said under its frames, and frame labels sit in a strip above the picture instead of over it.
- Past ten minutes, `watch_video` tells the agent to watch in ten-minute parts, one subagent each.
- `find_videos` tells the agent to hand long candidates to subagents when three or more run 20 minutes or longer.
- Contact sheets read a 480p format, so watching two minutes of a YouTube video takes about 1.2 s instead of 4.9 s.
