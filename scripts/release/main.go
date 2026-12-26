// Command release prepares what a tagged release publishes besides the binaries, from the
// tag, so no version is written down twice:
//
//	go run ./scripts/release notes v2.0.0             # the changelog's section, for the release body
//	go run ./scripts/release package v2.0.0 dist      # an MCP bundle per platform, and server.json
//
// package reads the folders the release workflow builds (rustle-mcp_<os>_<arch>/, each
// with the binary and LICENSE) and writes rustle-mcp_<os>_<arch>.mcpb and server.json into dist.
package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/vibeslop/rustle-mcp/v2/internal/rustle"
	"github.com/vibeslop/rustle-mcp/v2/internal/tools"
)

const (
	repository = "https://github.com/vibeslop/rustle-mcp"
	// registryName is Rustle's name in the MCP Registry, under the GitHub namespace the
	// registry lets this repository's workflow publish to.
	registryName = "io.github.vibeslop/rustle-mcp"
	// serverSchema is the server.json format, as the registry published it.
	serverSchema = "https://static.modelcontextprotocol.io/schemas/2025-12-11/server.schema.json"
	// manifestVersion is the MCPB manifest format (github.com/modelcontextprotocol/mcpb).
	manifestVersion = "0.4"
	summary         = "Watch video and hear speech and sounds from YouTube, web pages, media URLs and local files."
)

// platforms are the release's targets, in the order the workflow builds them.
var platforms = []struct{ goos, goarch string }{
	{"darwin", "arm64"}, {"darwin", "amd64"}, {"linux", "amd64"}, {"linux", "arm64"}, {"windows", "amd64"}, {"windows", "arm64"},
}

var tag = regexp.MustCompile(`^v\d+\.\d+\.\d+$`)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "release: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	switch {
	case len(args) == 2 && args[0] == "notes" && tag.MatchString(args[1]):
		changelog, err := os.ReadFile("CHANGELOG.md")
		if err != nil {
			return err
		}
		notes, err := section(changelog, args[1])
		if err != nil {
			return err
		}
		fmt.Print(notes)
		return nil
	case len(args) == 3 && args[0] == "package" && tag.MatchString(args[1]):
		return pack(args[1], ".", args[2])
	}
	return errors.New("usage: release notes vX.Y.Z | release package vX.Y.Z DIST")
}

// section is the body of the changelog's "## vX.Y.Z" section. A release without one fails,
// so every release says what changed for the tools.
func section(changelog []byte, version string) (string, error) {
	var body []string
	in := false
	for _, line := range strings.Split(strings.ReplaceAll(string(changelog), "\r\n", "\n"), "\n") {
		if strings.HasPrefix(line, "## ") {
			if in {
				break
			}
			in = strings.Fields(line)[1] == version
			continue
		}
		if in {
			body = append(body, line)
		}
	}
	notes := strings.TrimSpace(strings.Join(body, "\n"))
	if !in || notes == "" {
		return "", fmt.Errorf("CHANGELOG.md has no section \"## %s\": rename Unreleased to it before tagging", version)
	}
	if !strings.Contains(notes, "### Tool changes") {
		return "", fmt.Errorf("CHANGELOG.md's %s section has no \"### Tool changes\" list", version)
	}
	return notes + "\n", nil
}

// pack writes a bundle per platform from the built folders in from, and server.json
// pointing at them as release assets.
func pack(version, from, dist string) error {
	plain := strings.TrimPrefix(version, "v")
	listed, err := toolList()
	if err != nil {
		return err
	}
	var packages []any
	for _, p := range platforms {
		name := "rustle-mcp_" + p.goos + "_" + p.goarch
		binary := "rustle-mcp"
		if p.goos == "windows" {
			binary += ".exe"
		}
		program, err := os.ReadFile(filepath.Join(from, name, binary))
		if err != nil {
			return err
		}
		license, err := os.ReadFile(filepath.Join(from, name, "LICENSE"))
		if err != nil {
			return err
		}
		bundle, err := mcpb(plain, p.goos, binary, program, license, listed)
		if err != nil {
			return err
		}
		file := name + ".mcpb"
		if err := os.WriteFile(filepath.Join(dist, file), bundle, 0o644); err != nil {
			return err
		}
		sum := sha256.Sum256(bundle)
		packages = append(packages, ordered(
			"registryType", "mcpb",
			"identifier", repository+"/releases/download/"+version+"/"+file,
			"fileSha256", hex.EncodeToString(sum[:]),
			"transport", ordered("type", "stdio"),
		))
	}
	server := ordered(
		"$schema", serverSchema,
		"name", registryName,
		"title", "Rustle",
		"description", summary,
		"repository", ordered("url", repository, "source", "github"),
		"version", plain,
		"packages", packages,
	)
	data, err := json.MarshalIndent(server, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dist, "server.json"), append(data, '\n'), 0o644)
}

// toolList is the tools as the server lists them, so the bundle's list can't drift.
func toolList() ([]any, error) {
	settings, err := rustle.LoadSettings(rustle.MapEnv(map[string]string{}))
	if err != nil {
		return nil, err
	}
	var listed []any
	for _, t := range tools.NewServer(settings, tools.Default).Tools() {
		listed = append(listed, ordered("name", t.Name, "description", t.Description))
	}
	return listed, nil
}

// mcpb bundles the manifest, notices and one platform's executable.
// The manifest names one platform, since each bundle holds that platform's binary only.
func mcpb(version, goos, binary string, program, license []byte, listed []any) ([]byte, error) {
	platform := goos
	if goos == "windows" {
		platform = "win32"
	}
	manifest := ordered(
		"manifest_version", manifestVersion,
		"name", "rustle-mcp",
		"display_name", "Rustle",
		"version", version,
		"description", summary,
		"author", ordered("name", "VibeSlop", "url", "https://github.com/vibeslop"),
		"repository", ordered("type", "git", "url", repository),
		"homepage", repository,
		"support", repository+"/issues",
		"license", "MIT",
		"server", ordered(
			"type", "binary",
			"entry_point", "server/"+binary,
			"mcp_config", ordered("command", "${__dirname}/server/"+binary),
		),
		"tools", listed,
		"compatibility", ordered("platforms", []string{platform}),
	)
	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	z := zip.NewWriter(&out)
	for _, f := range []struct {
		name string
		mode os.FileMode
		data []byte
	}{
		{"manifest.json", 0o644, append(data, '\n')},
		{"LICENSE", 0o644, license},
		{"server/" + binary, 0o755, program},
	} {
		h := &zip.FileHeader{Name: f.name, Method: zip.Deflate}
		h.SetMode(f.mode)
		w, err := z.CreateHeader(h)
		if err != nil {
			return nil, err
		}
		if _, err := w.Write(f.data); err != nil {
			return nil, err
		}
	}
	if err := z.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// ordered is a JSON object that keeps its keys in the order given, as the formats'
// examples list them.
func ordered(pairs ...any) *rustle.Obj {
	o := rustle.NewObj()
	for i := 0; i+1 < len(pairs); i += 2 {
		o.Set(pairs[i].(string), pairs[i+1])
	}
	return o
}
