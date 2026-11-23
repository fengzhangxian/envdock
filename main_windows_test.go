package main

import (
	"path/filepath"
	"testing"
)

func TestDataRootDefaultsAndOverrides(t *testing.T) {
	t.Setenv("LOCALAPPDATA", `C:\Users\tester\AppData\Local`)
	t.Setenv("ENVDOCK_DATA_DIR", "")
	want := filepath.Join(`C:\Users\tester\AppData\Local`, "EnvDock", "Data")
	if got, err := dataRoot(""); err != nil || !samePath(got, want) {
		t.Fatalf("default data root = %q, %v; want %q", got, err, want)
	}
	if got, err := dataRoot(`D:\EnvDockData`); err != nil || !samePath(got, `D:\EnvDockData`) {
		t.Fatalf("override data root = %q, %v", got, err)
	}
	t.Setenv("ENVDOCK_DATA_DIR", `E:\FromEnv`)
	if got, err := dataRoot(""); err != nil || !samePath(got, `E:\FromEnv`) {
		t.Fatalf("env data root = %q, %v", got, err)
	}
}
