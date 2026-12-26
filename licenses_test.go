package main

import (
	"strings"
	"testing"
)

func TestLicensesTravelWithTheBinary(t *testing.T) {
	var text strings.Builder
	if err := writeLicenses(&text); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"VibeSlop", "Xiph.Org", "Xiaomi Corporation", "Apache License", "Florian Schmid", "CC BY-SA 4.0"} {
		if !strings.Contains(text.String(), want) {
			t.Errorf("missing %q from --licenses", want)
		}
	}
}
