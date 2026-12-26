---
name: Bug report
about: A tool returned an error or a wrong result
---

**Tool and arguments**
The tool you called and its arguments, e.g. `watch_video` with `{"source": "...", "frames": 12}`.

**Source**
For audio or video issues, include a timestamp and a public link or steps to generate a sample. Only attach recordings you have permission to share. Keep private recordings, access tokens, and signed URLs out of public reports.

**What you expected, and what you got**
The result's first line (its metadata) and any error code.

**Environment**
`rustle-mcp --version`, your OS, and the client (Claude Code, Codex, Cursor, or Antigravity).

`RUSTLE_TRACE=1` logs network fetches. Redact private URLs and tokens before sharing logs.
