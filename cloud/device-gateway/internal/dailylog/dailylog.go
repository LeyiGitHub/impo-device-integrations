package dailylog

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	DefaultRetentionDays = 30
	DefaultMaxBytes      = int64(256 << 20)
	DefaultTimeZone      = "Asia/Shanghai"
	dateLayout           = "2006-01-02"
)

type Config struct {
	ActivePath                string
	ArchiveDir                string
	RetentionDays             int
	MaxBytes                  int64
	Location                  *time.Location
	Now                       func() time.Time
	DisableBackgroundRotation bool
}

type Writer struct {
	mu        sync.Mutex
	config    Config
	file      *os.File
	day       string
	size      int64
	closed    bool
	asyncErr  error
	stop      chan struct{}
	done      chan struct{}
	closeOnce sync.Once
	closeErr  error
}

func ResolvePath(environmentKey, localDefault string, local bool) string {
	if value, configured := os.LookupEnv(environmentKey); configured {
		return strings.TrimSpace(value)
	}
	if local {
		return localDefault
	}
	return ""
}

func MirrorStderr(environmentPrefix string) bool {
	value := strings.TrimSpace(os.Getenv(environmentPrefix + "_LOG_MIRROR_STDERR"))
	enabled, err := strconv.ParseBool(value)
	return err == nil && enabled
}

func OpenFromEnv(activePath, environmentPrefix string) (*Writer, error) {
	config := Config{
		ActivePath:    activePath,
		RetentionDays: DefaultRetentionDays,
		MaxBytes:      DefaultMaxBytes,
	}
	if value := strings.TrimSpace(os.Getenv(environmentPrefix + "_LOG_RETENTION_DAYS")); value != "" {
		parsed, err := strconv.Atoi(value)
		if err != nil || parsed <= 0 {
			return nil, fmt.Errorf("%s_LOG_RETENTION_DAYS must be a positive integer", environmentPrefix)
		}
		config.RetentionDays = parsed
	}
	if value := strings.TrimSpace(os.Getenv(environmentPrefix + "_LOG_MAX_BYTES")); value != "" {
		parsed, err := strconv.ParseInt(value, 10, 64)
		if err != nil || parsed <= 0 {
			return nil, fmt.Errorf("%s_LOG_MAX_BYTES must be a positive integer", environmentPrefix)
		}
		config.MaxBytes = parsed
	}
	timeZone := strings.TrimSpace(os.Getenv(environmentPrefix + "_LOG_TIMEZONE"))
	if timeZone == "" {
		timeZone = DefaultTimeZone
	}
	location, err := time.LoadLocation(timeZone)
	if err != nil {
		return nil, fmt.Errorf("%s_LOG_TIMEZONE: %w", environmentPrefix, err)
	}
	config.Location = location
	if value := strings.TrimSpace(os.Getenv(environmentPrefix + "_LOG_ARCHIVE_DIR")); value != "" {
		config.ArchiveDir = value
	}
	return Open(config)
}

func Open(config Config) (*Writer, error) {
	config.ActivePath = strings.TrimSpace(config.ActivePath)
	if config.ActivePath == "" {
		return nil, fmt.Errorf("active log path is required")
	}
	if config.ArchiveDir == "" {
		config.ArchiveDir = filepath.Join(filepath.Dir(config.ActivePath), "archive")
	}
	if config.RetentionDays <= 0 {
		config.RetentionDays = DefaultRetentionDays
	}
	if config.MaxBytes <= 0 {
		config.MaxBytes = DefaultMaxBytes
	}
	if config.Location == nil {
		location, err := time.LoadLocation(DefaultTimeZone)
		if err != nil {
			return nil, err
		}
		config.Location = location
	}
	if config.Now == nil {
		config.Now = time.Now
	}
	if err := os.MkdirAll(filepath.Dir(config.ActivePath), 0o750); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(config.ArchiveDir, 0o750); err != nil {
		return nil, err
	}

	writer := &Writer{
		config: config,
		stop:   make(chan struct{}),
		done:   make(chan struct{}),
	}
	today := writer.currentDay()
	if err := writer.openActive(today); err != nil {
		return nil, err
	}
	info, err := writer.file.Stat()
	if err != nil {
		_ = writer.file.Close()
		return nil, err
	}
	if writer.size > 0 {
		modifiedDay := info.ModTime().In(config.Location).Format(dateLayout)
		if modifiedDay != today {
			writer.day = modifiedDay
			if err := writer.rotateLocked(today); err != nil {
				return nil, err
			}
		}
	}
	if err := writer.cleanupLocked(); err != nil {
		_ = writer.file.Close()
		return nil, err
	}
	if config.DisableBackgroundRotation {
		close(writer.done)
	} else {
		go writer.rotationLoop()
	}
	return writer, nil
}

func (w *Writer) Write(payload []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return 0, os.ErrClosed
	}
	if w.asyncErr != nil {
		return 0, w.asyncErr
	}
	today := w.currentDay()
	if today != w.day {
		if err := w.rotateLocked(today); err != nil {
			return 0, err
		}
	}
	if w.size > 0 && w.size+int64(len(payload)) > w.config.MaxBytes {
		if err := w.rotateLocked(today); err != nil {
			return 0, err
		}
	}
	written, err := w.file.Write(payload)
	w.size += int64(written)
	return written, err
}

func (w *Writer) Sync() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return os.ErrClosed
	}
	return w.file.Sync()
}

func (w *Writer) Close() error {
	w.closeOnce.Do(func() {
		close(w.stop)
		<-w.done
		w.mu.Lock()
		defer w.mu.Unlock()
		w.closed = true
		if w.file != nil {
			w.closeErr = w.file.Close()
		}
		if w.closeErr == nil {
			w.closeErr = w.asyncErr
		}
	})
	return w.closeErr
}

func (w *Writer) rotationLoop() {
	defer close(w.done)
	for {
		now := w.config.Now().In(w.config.Location)
		nextMidnight := time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, w.config.Location)
		delay := nextMidnight.Sub(now)
		if delay <= 0 {
			delay = time.Second
		}
		timer := time.NewTimer(delay)
		select {
		case <-w.stop:
			if !timer.Stop() {
				<-timer.C
			}
			return
		case <-timer.C:
			w.mu.Lock()
			if !w.closed {
				today := w.currentDay()
				if today != w.day {
					if err := w.rotateLocked(today); err != nil && w.asyncErr == nil {
						w.asyncErr = err
					}
				}
			}
			w.mu.Unlock()
		}
	}
}

func (w *Writer) openActive(day string) error {
	file, err := os.OpenFile(w.config.ActivePath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return err
	}
	w.file = file
	w.day = day
	w.size = info.Size()
	return nil
}

func (w *Writer) rotateLocked(nextDay string) error {
	archiveDay := w.day
	if w.file != nil {
		if err := w.file.Close(); err != nil {
			return err
		}
		w.file = nil
	}
	if w.size > 0 {
		archivePath, err := w.nextArchivePath(archiveDay)
		if err != nil {
			return err
		}
		if err := os.Rename(w.config.ActivePath, archivePath); err != nil {
			return err
		}
	}
	w.size = 0
	if err := w.openActive(nextDay); err != nil {
		return err
	}
	return w.cleanupLocked()
}

func (w *Writer) nextArchivePath(day string) (string, error) {
	base := filepath.Base(w.config.ActivePath)
	extension := filepath.Ext(base)
	stem := strings.TrimSuffix(base, extension)
	for sequence := 0; ; sequence++ {
		name := stem + "-" + day
		if sequence > 0 {
			name += "." + strconv.Itoa(sequence)
		}
		name += extension
		candidate := filepath.Join(w.config.ArchiveDir, name)
		if _, err := os.Stat(candidate); err != nil {
			if os.IsNotExist(err) {
				return candidate, nil
			}
			return "", err
		}
	}
}

func (w *Writer) cleanupLocked() error {
	entries, err := os.ReadDir(w.config.ArchiveDir)
	if err != nil {
		return err
	}
	now := w.config.Now().In(w.config.Location)
	cutoff := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, w.config.Location).
		AddDate(0, 0, -w.config.RetentionDays)
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		archiveDate, ok := w.archiveDate(entry.Name())
		if !ok || !archiveDate.Before(cutoff) {
			continue
		}
		if err := os.Remove(filepath.Join(w.config.ArchiveDir, entry.Name())); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

func (w *Writer) archiveDate(name string) (time.Time, bool) {
	base := filepath.Base(w.config.ActivePath)
	extension := filepath.Ext(base)
	stem := strings.TrimSuffix(base, extension)
	prefix := stem + "-"
	if !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, extension) {
		return time.Time{}, false
	}
	middle := strings.TrimSuffix(strings.TrimPrefix(name, prefix), extension)
	date := strings.SplitN(middle, ".", 2)[0]
	parsed, err := time.ParseInLocation(dateLayout, date, w.config.Location)
	return parsed, err == nil
}

func (w *Writer) currentDay() string {
	return w.config.Now().In(w.config.Location).Format(dateLayout)
}
