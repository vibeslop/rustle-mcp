package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const changelog = `# Changelog

## Unreleased

### Tool changes

- Nothing yet.

## v2.0.0

### Tool changes

- Removed listen.

### Other changes

- rustle-mcp update.

## v1.2.0

### Tool changes

- Removed read_transcript.
`

func TestSectionIsTheTagsNotesOnly(t *testing.T) {
	got, err := section([]byte(strings.ReplaceAll(changelog, "\n", "\r\n")), "v2.0.0")
	if err != nil {
		t.Fatal(err)
	}
	if want := "### Tool changes\n\n- Removed listen.\n\n### Other changes\n\n- rustle-mcp update.\n"; got != want {
		t.Errorf("got %q", got)
	}
	if _, err := section([]byte(changelog), "v2.0.1"); err == nil || !strings.Contains(err.Error(), "no section") {
		t.Errorf("a missing section: %v", err)
	}
	if _, err := section([]byte("## v3.0.0\n\nSomething.\n"), "v3.0.0"); err == nil || !strings.Contains(err.Error(), "Tool changes") {
		t.Errorf("a section without tool changes: %v", err)
	}
}

func TestPackWritesABundlePerPlatformAndServerJSON(t *testing.T) {
	from, dist := t.TempDir(), t.TempDir()
	const license = "Rustle and third-party notices"
	for _, p := range platforms {
		binary := "rustle-mcp"
		if p.goos == "windows" {
			binary += ".exe"
		}
		dir := filepath.Join(from, "rustle-mcp_"+p.goos+"_"+p.goarch)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "LICENSE"), []byte(license), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, binary), []byte(p.goos+"/"+p.goarch), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := pack("v2.0.0", from, dist); err != nil {
		t.Fatal(err)
	}
	var server struct {
		Name, Version, Description string
		Packages                   []struct {
			RegistryType, Identifier, FileSha256 string
			Transport                            struct{ Type string }
		}
	}
	data, err := os.ReadFile(filepath.Join(dist, "server.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &server); err != nil {
		t.Fatal(err)
	}
	if server.Description == "" || server.Description != summary {
		t.Fatalf("server.json description %q", server.Description)
	}
	if server.Name != "io.github.vibeslop/rustle-mcp" || server.Version != "2.0.0" || len(server.Packages) != len(platforms) {
		t.Fatalf("server.json %s", data)
	}
	for i, p := range platforms {
		pkg := server.Packages[i]
		file := "rustle-mcp_" + p.goos + "_" + p.goarch + ".mcpb"
		if pkg.Identifier != repository+"/releases/download/v2.0.0/"+file || pkg.RegistryType != "mcpb" || pkg.Transport.Type != "stdio" {
			t.Errorf("package %+v", pkg)
		}
		bundle, err := os.ReadFile(filepath.Join(dist, file))
		if err != nil {
			t.Fatal(err)
		}
		if sum := sha256.Sum256(bundle); hex.EncodeToString(sum[:]) != pkg.FileSha256 {
			t.Errorf("%s: fileSha256 %s doesn't match the file", file, pkg.FileSha256)
		}
		z, err := zip.NewReader(bytes.NewReader(bundle), int64(len(bundle)))
		if err != nil {
			t.Fatal(err)
		}
		files := map[string]*zip.File{}
		for _, f := range z.File {
			files[f.Name] = f
		}
		notices, err := fs.ReadFile(z, "LICENSE")
		if err != nil || string(notices) != license {
			t.Fatalf("%s: LICENSE = %q, %v", file, notices, err)
		}
		var manifest struct {
			Version, Description string
			Server               struct {
				EntryPoint string                   `json:"entry_point"`
				MCPConfig  struct{ Command string } `json:"mcp_config"`
			}
			Tools         []struct{ Name string }
			Compatibility struct{ Platforms []string }
		}
		r, _ := files["manifest.json"].Open()
		if err := json.NewDecoder(r).Decode(&manifest); err != nil {
			t.Fatal(err)
		}
		program := files[manifest.Server.EntryPoint]
		if program == nil || program.Mode()&0o100 == 0 {
			t.Fatalf("%s: no executable %s in %v", file, manifest.Server.EntryPoint, files)
		}
		r, _ = program.Open()
		if got, _ := io.ReadAll(r); string(got) != p.goos+"/"+p.goarch {
			t.Errorf("%s holds %q", file, got)
		}
		platform := map[string]string{"darwin": "darwin", "linux": "linux", "windows": "win32"}[p.goos]
		if manifest.Version != "2.0.0" || manifest.Description != server.Description ||
			manifest.Server.MCPConfig.Command != "${__dirname}/"+manifest.Server.EntryPoint ||
			len(manifest.Compatibility.Platforms) != 1 || manifest.Compatibility.Platforms[0] != platform || len(manifest.Tools) != 3 {
			t.Errorf("%s: manifest %+v", file, manifest)
		}
	}
}
