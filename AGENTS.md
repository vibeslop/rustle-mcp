# AGENTS.md

Rustle is a Go MCP server for video and audio from YouTube, web pages, media URLs and local files. One binary includes the decoders and sound models. Rustle can also run whisper.cpp when the user configures it. Local clients use stdio. Hosted clients use `rustle-mcp http`. Keep deployment to one command, `rustle-mcp deploy`.

The README is for people deciding to use Rustle. This file is for changing it.

## What we never compromise on

1. **Tokens.** Every result is sized for what the model is billed. Images are planned in Claude's 28 px patches (one token each, `ImageTokens` in `internal/rustle/client.go`), and metadata is one line of compact JSON. Tool descriptions and schemas are sent with every request, so `internal/tools/server_test.go` caps their size; a new argument has to earn its characters.
2. **What Rustle draws is what the model sees.** Harnesses resize and re-encode images past their limits (Claude Code: over 2000 px or 3.75 MB; Codex: shrinks to a 768 px short side unless asked for the original). Keep images inside them, or the model gets a worse picture than the one you tested.
3. **Speed.** Measure decoding, sound analysis and network requests before and after a change. Check a fresh call and a repeat. `RUSTLE_DEBUG=1` adds elapsed milliseconds to each result. `RUSTLE_TRACE=1` logs requests.
4. **Small.** Release binaries are about 40–42 MB, including 25.4 MB of model weights. The tunnel accounts for the external Go dependencies. Prefer a few lines of code to another package.
5. **Private.** Keep media processing on the machine running Rustle. No telemetry or inference API. Local Rustle contacts requested sources and fetches a YouTube visitor ID at startup. Cloudflare WARP registration requires local opt-in and is enabled by default on hosted servers.

Prefer simple systems and software that feels obvious. Find the real constraint, then make the smallest change that makes the behaviour unsurprising. Don't keep complexity because it exists, and don't add machinery because it looks thorough. These are defaults, not rules: the developer you are working with can override any of them.

## Glossary

- **Source**: what a tool's `source` argument names: a YouTube link or id, a web page, a media or HLS URL, or a local path. Resolved once into a **record** (`rustle.Record`) and cached.
- **Sheet** and **cell**: a contact-sheet image from `watch_video`, and one frame in it, labelled `#n m:ss.ss` in a strip above it, never over the picture. Consecutive near-identical frames share one cell (`#3-5 ...`). The text after a sheet repeats each label, followed by speech and sounds between that cell and the next.
- **Crop**: `[x, y, w, h]` as fractions of the frame from the top left. A crop gets the whole frame's pixel budget and is enlarged up to 4x when small.
- **Watching and overview.** By default, `watch_video` samples one frame per second for up to two minutes (`MaxFrames`) from `start_seconds`, with the available speech and sounds. When more than ten minutes remain, it suggests splitting the work into ten-minute parts for subagents. Setting `frames` spreads samples across the span and normally gives a digest. `frames=0` returns speech alone. For audio files, omit `frames` to include sounds.
- **Digest**: an overview's transcript, the key sentences verbatim, about a third of the words.
- **Patch**: Claude's 28 x 28 px image unit, one token.
- **Client** or **harness**: the app running the agent: Claude Code, Codex, Cursor, Antigravity. Every harness gets the same results, whatever name it gives: a server can't verify a name, and names change when a harness is renamed. `internal/tools/harness_test.go` runs the same calls under each name.
- **Window**: a few seconds of a YouTube stream fetched by byte range, cached, and decoded. Uncropped sheets read a 480p format (`sheet`), single frames and crops the sharpest up to 1080p (`video`).
- **Storyboard**: YouTube's grid of small thumbnails, used for cheap overviews.
- **Letters** are approximate speech sounds written in a shared Latin alphabet.
- **Sound labels** can be tentative. For unnamed sounds, preserve useful measurements such as pitch, timing and repetition. Compare repeats within one recording using the audio alone.

## Where things are

- `main.go` handles startup, CLI help, version reporting, and `http`. `deploy.go` deploys Rustle to Vercel.
- `tunnel.go` and `warp.go` configure the WireGuard tunnel in `internal/tunnel`. Locally, the tunnel is opt-in and only retries blocked YouTube requests. A hosted server tries it first for external requests by default.
- `setup.go` configures Claude Code, Codex, Cursor, and Antigravity. `checklist.go` reads selections through `internal/term`.
- `install.sh` and `install.ps1` download the latest release and run setup. Keep installation to one command. `update.go` replaces the binary only when the user asks. `licenses.go` embeds notices so they survive installation and updates.
- `internal/mcp`: the JSON-RPC transports, stdio and Streamable HTTP (`http.go`; `Dockerfile`, `Dockerfile.vercel` and `vercel.json` host it). `internal/tools`: tool schemas, argument parsing, how results are rendered, one file per tool, and handing calls YouTube refuses to a backup server (`backup.go`). `watch_video` combines frames, speech, and sounds in `internal/tools/watch.go`. `transcript.go` reads captions, `speech.go` handles phonetic speech, and `sounds.go` and `voices.go` place sound labels and speaker changes on the timeline. `soundtrack.go` shares decoded audio across those analyses.
- `internal/source`: turning a source into a record (`Identify`, `Resolve`, `Probed`, `MediaInput`), web pages and local folders.
- `internal/youtube`: player requests, captions, DASH windows, storyboards, search.
- `internal/media`: from a file or link to frames and sound: which samples to decode, how many at once, sheet layout. It stands on `internal/container` (MP4, Matroska and WebM, MPEG-TS, Ogg, MP3, FLAC, WAV, HLS: what is where in a file, read by byte range), `internal/codec` (a package per codec, written from its specification, behind the interfaces in `codec.go`; `progress.go` lets a decoder work on several pictures at once) and `internal/picture` (scaling, turning and colors).
- `internal/hearing`: the models that hear, in Go with assembly kernels, and their weights: sounds (`listen.go`) and letters (`letters.go`). `scripts/hearing` makes the weights, `scripts/hearbench` measures them. `internal/acoustics`: what needs no model, such as loudness, left and right, repeats, tones followed through other sounds (`tones.go`), textures (`texture.go`), one bell or several (`several.go`), and Morse code and phone keys (`signals.go`).
- `internal/imaging`: the JPEG and PNG encoders and the bitmap font.
- `internal/transcript`: caption parsing, paragraphs, search and the digest.
- `internal/rustle`: what every package shares: settings, errors, records, the cache, ordered metadata (`Obj`, `Compact`). `internal/fetch`: HTTP, and the routes it moves down while YouTube refuses one (`routes.go`); `internal/jsonv`: order-preserving JSON for YouTube's responses.
- Tests sit next to the code (`*_test.go`), offline; fixtures are generated where possible (`internal/testmedia`). `scripts/smoke`: every tool against live YouTube.

## Commands

```sh
go build -o rustle-mcp .    # the binary .mcp.json points at
go vet ./...
go test ./...               # offline, media comparisons need ffmpeg
go run ./scripts/smoke      # builds, then calls every tool on live YouTube; needs the network
docker build -t rustle-mcp . && docker run -p 8080:8080 -e RUSTLE_TOKEN=dev rustle-mcp
go run ./scripts/smoke http://localhost:8080/mcp/dev                 # the same checks, hosted
./rustle-mcp deploy --name rustle-mcp-test   # a deployment of this checkout to try
```

To release, rename CHANGELOG.md's "Unreleased" heading to the version (`## v1.2.3`), commit, then tag the commit and push the tag: `git tag v1.2.3 && git push origin v1.2.3`. The tag starts `.github/workflows/release.yml`, which runs CI, fails if the changelog has no section for the tag, cross-compiles a binary per platform, and publishes them as a GitHub release with an MCP bundle per platform, `server.json`, checksums and provenance attestations (`scripts/release` writes the bundles and `server.json` from the tag). The section's "Tool changes" lists every tool, argument and description that changed, since agents and their users see those. Removing or renaming a tool or argument is a new major version, with a new `/vN` module path. The install scripts fetch from `releases/latest/download/` and `rustle-mcp update` from the latest tag's downloads, so asset names carry no version.

## Ways to hurt yourself

- **Fixing one source path.** The most common defect here is a change that works on the file you tested and is missing everywhere else. Sources take different paths: local MP4 and MOV (keyframes read from the file's own index; screen recordings run at variable rates, so a record's frame rate is the peak, not the average), Matroska and WebM (an index of clusters, and frames in the middle of one), MPEG-TS (no index; seeks overshoot), YouTube (byte-range windows, read by their boxes and decoded keyframes first, and storyboards), direct URLs and HLS, and audio-only files. Before calling a media change done, walk the list. `internal/tools/watch_test.go`, `frame_test.go` and `internal/youtube/media_test.go` cover most of it.
- **Fused multiply-adds.** On arm64 Go may compute `a*b + c` in one instruction that skips the product's rounding, so a time or size can land a millisecond or a pixel off. Where a product feeds a sum and the result is shown or compared, round the product first with an explicit conversion: `float64(a*b) + c`. `rustle.Round` does this for its argument.
- **Changing a published record.** Records are shared by concurrent calls; code that learns more about a source stores a changed copy (`record.Copy()`, then `rustle.SaveRecord`), never edits the one it was handed.
- **Testing an old build.** Clients run the binary, not the source. Rebuild and reconnect the server before judging a change through a client. Don't kill MCP server processes you didn't start: you may be running inside the client that owns them.
- **Letting the tool surface drift.** Every character in a description or schema is paid on every request. Put guidance in a result's `hint` or notes, where it costs only when it applies.
- **Changing an image size casually.** It changes the token cost and can cross a harness limit. Check `ImageTokens` and the harness limits above, and keep sheets in whole patches.
- **Assuming one client.** Over HTTP, many clients share one process, and any instance of it may answer a request. What differs per client travels with each request: the client's name rides in the session id (`internal/mcp/http.go`), request ids are only unique within a session, and local files are off unless `RUSTLE_MEDIA_ROOTS` names folders.
- **Moving the hosted server.** YouTube trusts some addresses more than others, the trust is a probability rather than a list, and it changes: Washington's WARP exit went from refused to accepted within an hour. In October 2026, from Vercel over WARP's IPv4, 20 videos passed in Frankfurt, Washington, San Francisco, São Paulo, Sydney and Cape Town, and were refused in London, Tokyo, Singapore and Mumbai; WARP's IPv6 exits were refused five times in six. That is why a deployment is two servers in two regions (`deploy.go`, `internal/tools/backup.go`) and why the tunnel is IPv4 only (`tunnel.go`). Run the smoke script against a deployment before changing any of it.
- **Network in tests.** Tests must pass offline; stub requests with `fetch.SetTransport` as the existing tests do. Live checks belong in `scripts/smoke`.
- **Third-party content in the repo.** Don't commit real transcripts, lyrics or other people's video files as fixtures. Generate them.

## Conventions

- Comments say why the code is this way, not what it does. Keep them true when the code changes.
- Errors an agent sees are `*rustle.Error`s with a `Code`, `Retryable`, and a `Recovery` sentence that names the fix the agent should make.
- Arguments are forgiving: clamp or ignore with a note in the result rather than fail.
- Calls run concurrently: package-level state needs a lock, and work several callers share runs detached from any one caller's cancellation (`rustle.Flight`, `rustle.Detach`).
- The README describes behaviour for users; internals go in code comments or here.
- A pull request title says what changed and why it matters, for example "watch_video: follow one region with crop". Run `gofmt`, `go vet ./...` and `go test ./...`, and `go run ./scripts/smoke` when YouTube code changed.
