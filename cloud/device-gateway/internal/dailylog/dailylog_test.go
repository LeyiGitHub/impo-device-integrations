package dailylog

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func testLocation(t *testing.T) *time.Location {
	t.Helper()
	location, err := time.LoadLocation(DefaultTimeZone)
	if err != nil {
		t.Fatal(err)
	}
	return location
}

func TestWriterRotatesAtDateBoundary(t *testing.T) {
	location := testLocation(t)
	now := time.Date(2026, time.August, 3, 23, 59, 0, 0, location)
	root := t.TempDir()
	active := filepath.Join(root, "service.jsonl")
	archive := filepath.Join(root, "archive")
	writer, err := Open(Config{
		ActivePath: active, ArchiveDir: archive, RetentionDays: 30, MaxBytes: 1024,
		Location: location, Now: func() time.Time { return now }, DisableBackgroundRotation: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write([]byte("{\"day\":1}\n")); err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Minute)
	if _, err := writer.Write([]byte("{\"day\":2}\n")); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	archived, err := os.ReadFile(filepath.Join(archive, "service-2026-08-03.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	current, err := os.ReadFile(active)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(archived), "{\"day\":1}\n"; got != want {
		t.Fatalf("archived log = %q, want %q", got, want)
	}
	if got, want := string(current), "{\"day\":2}\n"; got != want {
		t.Fatalf("active log = %q, want %q", got, want)
	}
}

func TestWriterRotatesBySizeWithoutOverwritingArchive(t *testing.T) {
	location := testLocation(t)
	now := time.Date(2026, time.August, 3, 12, 0, 0, 0, location)
	root := t.TempDir()
	active := filepath.Join(root, "service.jsonl")
	archive := filepath.Join(root, "archive")
	if err := os.MkdirAll(archive, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(archive, "service-2026-08-03.jsonl"), []byte("existing\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	writer, err := Open(Config{
		ActivePath: active, ArchiveDir: archive, RetentionDays: 30, MaxBytes: 5,
		Location: location, Now: func() time.Time { return now }, DisableBackgroundRotation: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write([]byte("1234")); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write([]byte("56")); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(archive, "service-2026-08-03.1.jsonl")); err != nil || string(got) != "1234" {
		t.Fatalf("size archive = %q, error = %v", got, err)
	}
	if got, err := os.ReadFile(active); err != nil || string(got) != "56" {
		t.Fatalf("active log = %q, error = %v", got, err)
	}
}

func TestWriterArchivesStaleActiveFileAndCleansExpiredArchives(t *testing.T) {
	location := testLocation(t)
	now := time.Date(2026, time.August, 3, 9, 0, 0, 0, location)
	root := t.TempDir()
	active := filepath.Join(root, "service.jsonl")
	archive := filepath.Join(root, "archive")
	if err := os.MkdirAll(archive, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(active, []byte("yesterday\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	yesterday := now.AddDate(0, 0, -1)
	if err := os.Chtimes(active, yesterday, yesterday); err != nil {
		t.Fatal(err)
	}
	expired := filepath.Join(archive, "service-2026-06-01.jsonl")
	recent := filepath.Join(archive, "service-2026-07-20.jsonl")
	for _, name := range []string{expired, recent} {
		if err := os.WriteFile(name, []byte("archive\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writer, err := Open(Config{
		ActivePath: active, ArchiveDir: archive, RetentionDays: 30, MaxBytes: 1024,
		Location: location, Now: func() time.Time { return now }, DisableBackgroundRotation: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(archive, "service-2026-08-02.jsonl")); err != nil || string(got) != "yesterday\n" {
		t.Fatalf("stale archive = %q, error = %v", got, err)
	}
	if _, err := os.Stat(expired); !os.IsNotExist(err) {
		t.Fatalf("expired archive still exists: %v", err)
	}
	if _, err := os.Stat(recent); err != nil {
		t.Fatalf("recent archive was removed: %v", err)
	}
}

func TestResolvePathHonorsExplicitDisable(t *testing.T) {
	t.Setenv("SERVICE_LOG_FILE", "")
	if got := ResolvePath("SERVICE_LOG_FILE", "logs/service.jsonl", true); got != "" {
		t.Fatalf("ResolvePath() = %q, want explicit disable", got)
	}
}
