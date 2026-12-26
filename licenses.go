package main

import (
	"embed"
	"fmt"
	"io"
	"io/fs"
)

// Install and update keep only the executable. Release builds add LICENSE.dependencies.
//
//go:embed LICENSE* internal/codec/opus/LICENSE internal/hearing/weights/LICENSE* internal/hearing/weights/README.md
var notices embed.FS

func writeLicenses(w io.Writer) error {
	return fs.WalkDir(notices, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := notices.ReadFile(path)
		if err != nil {
			return err
		}
		if path != "LICENSE" {
			if _, err := fmt.Fprintf(w, "\n\n%s\n\n", path); err != nil {
				return err
			}
		}
		_, err = w.Write(data)
		return err
	})
}
