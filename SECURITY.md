# Security

Rustle runs on your machine and acts on what an agent passes it: it reads local files under its media roots, fetches URLs, and decodes the video and sound it finds there. Issues that matter most are ways around those limits, such as reading a file outside the media roots, a remote page or playlist reaching local files, or a video that crashes Rustle or makes it use memory or time without end.

Please report vulnerabilities privately through GitHub's "Report a vulnerability" button on the Security tab, not in a public issue. Include the source or arguments that trigger it and what they let you do.

To check that a release file was built by this repository's release workflow, run `gh attestation verify rustle-mcp_darwin_arm64.tar.gz --repo vibeslop/rustle-mcp` with the file's name.
