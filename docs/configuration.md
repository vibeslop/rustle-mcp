# Configuration

Rustle needs no configuration. Every setting is an optional environment variable. On your computer, put it in the `env` block of Rustle's entry in your agent's MCP config, then restart the agent:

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

`rustle-mcp setup json` prints this entry with your binary's path. On a hosted server, set the variables on the host instead; `rustle-mcp deploy` sets what Vercel needs (see [Hosting](hosting.md)).

## Hearing

Rustle reads YouTube captions or a matching `.srt` or `.vtt` file next to a local recording. If captions are missing, Rustle can write speech as it sounds using Latin letters. These readings can miss words or get them wrong.

For sound labels and sound searches, use spans of ten minutes or less. `frames=0` requests speech alone.

Set `RUSTLE_SPEECH=0` to disable built-in speech transcription. Sound detection still works.

If you set `RUSTLE_WHISPER_MODEL` to a ggml model file and install `whisper-cli`, Rustle uses [whisper.cpp](https://github.com/ggml-org/whisper.cpp) for transcription and offers the `transcribe` argument.

## Local files

**`RUSTLE_MEDIA_ROOTS`** names the folders local videos may come from, separated by `:` (`;` on Windows). By default it's your home folder. The temp folder and the agent's working folder are always allowed, and an empty value turns local files off.

## Cache and speed

`RUSTLE_CACHE` sets the folder for video records, captions, downloaded stream segments, transcripts and measurements of sounds and speakers. The default is `$XDG_CACHE_HOME/rustle-mcp` if set, otherwise `~/Library/Caches/rustle-mcp` on macOS and `~/.cache/rustle-mcp` elsewhere.

**`RUSTLE_CACHE_MB`** is the cache's size, 2048 by default. When it fills, the videos used longest ago go first.

**`RUSTLE_WORKERS`** is how many processor cores decoding may use. By default it's the number of CPU cores, and at least 2.

**`RUSTLE_PREFETCH`** fetches the visitor id YouTube requires when Rustle starts, so the first YouTube call is faster. It's on by default; `0` makes Rustle contact YouTube only when an agent asks it to.

**`RUSTLE_TRANSCRIPT_CHARS`** is the most transcript one call returns, 45,000 characters by default. Speech past it continues in the next call.

## Hosted servers

These matter only when Rustle runs on a server; [Hosting](hosting.md) explains when you'd want that.

**`RUSTLE_TOKEN`** is required by `rustle-mcp http`. It's the secret in the server's address, `/mcp/<token>`, and is also accepted as a bearer token.

**`PORT`** is the port `rustle-mcp http` listens on, 8080 by default. Hosts usually set it.

**`RUSTLE_BACKUP`** is another Rustle server's address. Calls YouTube refuses here go there instead. `rustle-mcp deploy` sets it.

## Network

Local Rustle tries your usual connection first. With `RUSTLE_WARP=1`, it can register a Cloudflare WARP device and retry through the tunnel if YouTube refuses that connection. Only YouTube requests use this fallback.

A hosted server tries the tunnel first for external requests. Set `RUSTLE_WARP=0` to disable automatic WARP registration. On either server, `WIREGUARD_CONFIG` supplies your own WireGuard profile and takes precedence over `RUSTLE_WARP`. The tunnel only carries Rustle traffic.

`HTTPS_PROXY` sets a proxy for the usual connection. `RUSTLE_PROXIES` replaces the default routes with a comma-separated list. Use `direct` for a connection without a proxy or tunnel.

## Debugging

**`RUSTLE_DEBUG=1`** adds each call's time, in milliseconds, to its result.

**`RUSTLE_TRACE=1`** logs every network request to stderr.
