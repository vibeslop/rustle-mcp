# Security

Rustle runs locally or on an HTTP server. It fetches URLs, decodes video and audio, and reads files within its configured [media roots](docs/configuration.md#local-files). Report any way to bypass those limits, access local files through a remote page or playlist, crash Rustle, or exhaust memory or CPU with a media file.

Please report vulnerabilities privately through GitHub's "Report a vulnerability" button on the Security tab, not in a public issue. Include the source or arguments that trigger it and what they let you do.

To check that a release file was built by this repository's release workflow, run `gh attestation verify rustle-mcp_darwin_arm64.tar.gz --repo vibeslop/rustle-mcp` with the file's name.
