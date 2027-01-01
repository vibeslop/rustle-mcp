# Run Rustle over HTTP on $PORT. Set RUSTLE_TOKEN before starting the server.
# See docs/hosting.md for connection instructions.
# Dockerfile.vercel is the same image for Vercel: change both together. Images are pinned by
# digest, so a build gets the bytes it was tested with, and Dependabot proposes updates.
FROM golang:1.27.5-alpine@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS build
WORKDIR /src
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o /out/rustle-mcp .

FROM alpine:3.24@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf
COPY --from=build /out/ /usr/local/bin/
# Free tiers give a fraction of a CPU, about 512 MB of memory and a small disk.
ENV RUSTLE_CACHE=/tmp/rustle-mcp RUSTLE_CACHE_MB=512 RUSTLE_WORKERS=2
USER nobody
EXPOSE 8080
CMD ["rustle-mcp", "http"]
