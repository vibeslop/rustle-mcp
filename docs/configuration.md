# Configuration

Local Rustle works without configuration. For HTTP, set `RUSTLE_TOKEN`. Put local settings in the `env` block of your client’s MCP configuration and restart the server.

```json
{
  "mcpServers": {
    "rustle": {
      "command": "/path/to/rustle-mcp",
      "env": { "RUSTLE_CACHE_MB": "4096" }
    }
  }
}
```

`rustle-mcp setup json` prints the server entry with your executable’s path. The example adds a larger cache. On a hosted server, set the variables on the host. [`rustle-mcp deploy`](hosting.md) sets the token and backup address on Vercel.

## Speech and sounds

Rustle reads YouTube captions or a matching `.srt` or `.vtt` file next to a local recording. For example, put `demo.srt` beside `demo.mp4`. Without captions, the built-in speech model writes approximate pronunciations in Latin letters. Check names and exact wording against the recording.

For sound labels, repeats, and sound searches, use spans of up to ten minutes. Set `start_seconds` and `end_seconds` to narrow the span. For longer videos, use `next_start_seconds` from the result to continue. `frames=0` skips sound detection and returns speech alone.

`RUSTLE_SPEECH=0` disables the built-in speech model. Captions and sound detection still work.

To use [whisper.cpp](https://github.com/ggml-org/whisper.cpp), put `whisper-cli` on the server’s `PATH` and set `RUSTLE_WHISPER_MODEL` to a ggml model file. Rustle then uses Whisper for transcription and offers `transcribe=true` to transcribe even when captions exist.

## Local files

`RUSTLE_MEDIA_ROOTS` lists folders Rustle can read for video and audio. Separate paths with `:` on macOS and Linux or `;` on Windows.

- By default, local Rustle includes your home folder. A custom list replaces it.
- When file access is enabled, Rustle also includes its working directory, the system temporary directory, and `/tmp`.
- An empty value disables local files. HTTP servers disable them by default.

## Cache and speed

`RUSTLE_CACHE` sets the folder for media records, captions, downloaded stream segments, transcripts, and measurements of sounds and speakers. The default is `$XDG_CACHE_HOME/rustle-mcp` if set, otherwise `~/Library/Caches/rustle-mcp` on macOS and `~/.cache/rustle-mcp` elsewhere.

`RUSTLE_CACHE_MB` limits the cache to 2048 MiB by default. Rustle evicts the least recently used sources first.

`RUSTLE_WORKERS` limits how many decoders can run at once. The default is the number of logical CPUs, with a minimum of two.

The standard Docker image sets a 512 MiB cache. The Vercel image sets 256 MiB. Both use two workers.

By default, Rustle fetches a YouTube visitor ID at startup to speed up the first request. Set `RUSTLE_PREFETCH=0` to skip this step.

`RUSTLE_TRANSCRIPT_CHARS` sets the transcript budget per call. The default is 45,000 characters. If the result includes `next_start_seconds`, pass that value as `start_seconds` to continue.

## HTTP and backup servers

See [Hosting](hosting.md) for deployment instructions.

`RUSTLE_TOKEN` is required by `rustle-mcp http`. Clients can put it in the address `/mcp/<token>` or send it as a bearer token.

`PORT` sets the HTTP port. The default is `8080`.

`RUSTLE_BACKUP` sets the address of another Rustle server. If YouTube rejects a request, Rustle can forward the tool call and its arguments to that server. `rustle-mcp deploy` sets this automatically.

## Network

Local Rustle tries your usual connection first. With `RUSTLE_WARP=1`, it can register a Cloudflare WARP device and retry through the tunnel if YouTube refuses that connection. Only YouTube requests use this fallback.

A hosted server tries the tunnel first for external requests. Set `RUSTLE_WARP=0` to disable automatic WARP registration. On either server, `WIREGUARD_CONFIG` supplies your own WireGuard profile and takes precedence over `RUSTLE_WARP`. The tunnel only carries Rustle traffic.

`HTTPS_PROXY` sets a proxy for the usual connection. `RUSTLE_PROXIES` replaces the default routes with a comma-separated list. Use `direct` for a connection without a proxy or tunnel.

## Debugging

`RUSTLE_DEBUG=1` adds each call's time, in milliseconds, to its result.

`RUSTLE_TRACE=1` logs fetch times, routes, and URLs to stderr. Remove private URLs and tokens before sharing logs.
