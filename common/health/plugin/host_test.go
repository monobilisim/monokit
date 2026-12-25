package plugin

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
)

func TestIsLoadablePluginName(t *testing.T) {
	tests := []struct {
		name string
		goos string
		file string
		want bool
	}{
		{name: "linux binary", goos: "linux", file: "garageHealth", want: true},
		{name: "linux tmp", goos: "linux", file: "garageHealth.tmp", want: false},
		{name: "linux upper tmp", goos: "linux", file: "garageHealth.TMP", want: false},
		{name: "linux bak", goos: "linux", file: "garageHealth.bak", want: false},
		{name: "linux upper bak", goos: "linux", file: "garageHealth.BAK", want: false},
		{name: "linux hidden", goos: "linux", file: ".garageHealth", want: false},
		{name: "windows exe", goos: "windows", file: "garageHealth.exe", want: true},
		{name: "windows upper exe", goos: "windows", file: "garageHealth.EXE", want: true},
		{name: "windows hidden exe", goos: "windows", file: ".garageHealth.exe", want: false},
		{name: "windows exe tmp", goos: "windows", file: "garageHealth.exe.tmp", want: false},
		{name: "windows exe bak", goos: "windows", file: "garageHealth.exe.bak", want: false},
		{name: "windows non-exe", goos: "windows", file: "garageHealth", want: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := isLoadablePluginName(tc.goos, tc.file); got != tc.want {
				t.Fatalf("isLoadablePluginName(%q, %q) = %v, want %v", tc.goos, tc.file, got, tc.want)
			}
		})
	}
}

func TestLoadAllSkipsStagingBackupHiddenAndNonExecutableFiles(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell script marker")
	}

	dir := t.TempDir()
	markerDir := t.TempDir()

	writeExecutable := func(name string) string {
		marker := filepath.Join(markerDir, name+".ran")
		script := "#!/bin/sh\necho ran > \"" + marker + "\"\nexit 1\n"
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
		return marker
	}

	skippedMarkers := map[string]string{
		"garageHealth.tmp": writeExecutable("garageHealth.tmp"),
		"garageHealth.bak": writeExecutable("garageHealth.bak"),
		".garageHealth":    writeExecutable(".garageHealth"),
	}
	validMarker := writeExecutable("garageHealth")

	targetDir := t.TempDir()
	symlinkMarker := filepath.Join(markerDir, "validlink.ran")
	symlinkTarget := filepath.Join(targetDir, "targetPlugin")
	if err := os.WriteFile(symlinkTarget, []byte("#!/bin/sh\necho ran > \""+symlinkMarker+"\"\nexit 1\n"), 0o755); err != nil {
		t.Fatalf("write targetPlugin: %v", err)
	}
	if err := os.Symlink(symlinkTarget, filepath.Join(dir, "validlink")); err != nil {
		t.Fatalf("symlink validlink: %v", err)
	}

	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("not a plugin"), 0o644); err != nil {
		t.Fatalf("write notes.txt: %v", err)
	}
	subDir := filepath.Join(dir, "subdir")
	if err := os.Mkdir(subDir, 0o755); err != nil {
		t.Fatalf("mkdir subdir: %v", err)
	}
	if err := os.Symlink(subDir, filepath.Join(dir, "dirlink")); err != nil {
		t.Fatalf("symlink dirlink: %v", err)
	}
	if err := os.Symlink(filepath.Join(dir, "missing-target"), filepath.Join(dir, "brokenlink")); err != nil {
		t.Fatalf("symlink brokenlink: %v", err)
	}

	var buf bytes.Buffer
	origLogger := log.Logger
	log.Logger = zerolog.New(&buf)
	t.Cleanup(func() {
		log.Logger = origLogger
		CleanupAll()
	})

	if err := LoadAll(dir); err != nil {
		t.Fatalf("LoadAll returned unexpected error: %v", err)
	}

	for name, marker := range skippedMarkers {
		if _, err := os.Stat(marker); err == nil {
			t.Errorf("LoadAll executed skipped file %q", name)
		}
	}
	if _, err := os.Stat(validMarker); err != nil {
		t.Errorf("LoadAll did not attempt valid executable plugin: %v", err)
	}
	if _, err := os.Stat(symlinkMarker); err != nil {
		t.Errorf("LoadAll did not attempt valid symlinked plugin: %v", err)
	}

	logs := buf.String()
	for _, skipped := range []string{"garageHealth.tmp", "garageHealth.bak", ".garageHealth", "notes.txt", "subdir", "dirlink", "brokenlink"} {
		if strings.Contains(logs, skipped) {
			t.Errorf("LoadAll logged error for skipped entry %q:\n%s", skipped, logs)
		}
	}
}
