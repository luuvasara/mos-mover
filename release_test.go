package main

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"mover/internal/mover"
)

func TestDefaultsAndSavedSettings(t *testing.T) {
	file := filepath.Join(t.TempDir(), "settings.json")
	// no file: the documented defaults
	got, err := mover.ReadSettings(file)
	want := mover.Settings{Moves: []mover.Move{}, KeepFree: 5, SkipParity: true, Schedule: mover.Schedule{Cron: "40 3 * * *"},
		After: mover.AfterRun{Minutes: 240}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("without a settings file: %+v %v", got, err)
	}
	save(t, file, `{"keep_free_gib":20}`)
	got, err = mover.ReadSettings(file)
	if err != nil || reflect.DeepEqual(got, want) {
		t.Fatalf("control: the person's settings are not read: %+v %v", got, err)
	}
}

// The defaults are in the program: the repository has no settings.json, a file here could
// replace saved settings.
func noSettingsFile(t *testing.T) {
	t.Helper()
	if _, err := os.Stat("settings.json"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("no settings.json in the repository: %v", err)
	}
}

// save writes a person's settings.
func save(t *testing.T, file, mine string) {
	t.Helper()
	noSettingsFile(t)
	if err := os.WriteFile(file, []byte(mine), 0o600); err != nil {
		t.Fatal(err)
	}
}

// homepage, support and author are written once, in the listing; the page's build adds them
// to the manifest.
func TestListingFieldsOnce(t *testing.T) {
	read := func(file string) string {
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	var listing struct{ Homepage, Support, Author string }
	if err := json.Unmarshal([]byte(read("plugins/mover.json")), &listing); err != nil {
		t.Fatal(err)
	}
	if listing.Homepage == "" || listing.Support == "" || listing.Author == "" {
		t.Fatalf("the listing lacks one of them: %+v", listing)
	}
	if twice := regexp.MustCompile(`(?m)^\s*(homepage|author|support|donate):`).FindString(read("page/plugin.config.js")); twice != "" {
		t.Fatal("also written in page/plugin.config.js:", twice)
	}
	if !strings.Contains(read("page/vite.config.js"), "plugins/${config.name}.json") {
		t.Fatal("the build does not read the listing")
	}
}
