# Hosting

Run Rustle over HTTP if your agent can’t start a local program. The server fetches and decodes media, runs the sound models, and caches the results. Your agent receives frames and text.

## Deploy to Vercel

Run `rustle-mcp deploy`. Rustle uses the installed Vercel CLI or runs it through `npx`. Sign in to Vercel if prompted.

The command deploys two servers, checks YouTube access from both, and prints one address for your clients. Keep the address private. It contains the access token.

- On claude.ai, open **Connectors** and choose **Add custom connector**. Paste the full address, continue, and select **No sign-in**. [Claude’s connector guide](https://support.claude.com/en/articles/11175166-get-started-with-custom-connectors-using-remote-mcp) covers organization settings.
- For Claude Code, Codex, or Cursor, use the command or configuration that `deploy` prints.

From a Rustle checkout, `deploy` builds that checkout. Elsewhere, a release binary deploys its own version. After updating, run `deploy` again on the same machine with the same project name to reuse the saved token.

`--name` sets the project name, which defaults to `rustle-mcp`. `--region` sets the primary region, which defaults to Frankfurt (`fra1`). The backup runs in Washington (`iad1`), or in Frankfurt if Washington is primary.

## How Rustle reaches YouTube

YouTube sometimes rejects requests from hosting providers. By default, hosted Rustle routes external requests through a built-in WireGuard tunnel. It registers a Cloudflare WARP device when it first needs the tunnel and can reuse the saved profile. If YouTube still refuses a request, Rustle can pass the call to the backup server.

## Run Rustle on another host

Build the repository’s `Dockerfile` or run `rustle-mcp http`. Set `RUSTLE_TOKEN` to a long random string. Rustle listens on `PORT`, which defaults to `8080`.

Open `https://your-host/` for connection instructions. Give your client `https://your-host/mcp/<token>` or send the token as a bearer token.

Local files are off by default. `RUSTLE_MEDIA_ROOTS` refers to folders on the server. See [Configuration](configuration.md) for file access, cache limits, and network settings.
