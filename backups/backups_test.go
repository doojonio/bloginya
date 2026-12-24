package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"filippo.io/age"
	"golang.org/x/oauth2"
)

func TestScheduleNextAndPrev(t *testing.T) {
	sc, err := parseSchedule(scheduleConfig{Weekday: "Sunday", Time: "03:00", Timezone: "UTC"})
	if err != nil {
		t.Fatal(err)
	}

	// 2026-12-24 is a Thursday
	now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	if got, want := sc.next(now), time.Date(2026, 12, 27, 3, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("next = %s, want %s", got, want)
	}
	if got, want := sc.prev(now), time.Date(2026, 12, 20, 3, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("prev = %s, want %s", got, want)
	}

	// exactly on the slot: it is "prev", the next one is a week later
	slot := time.Date(2026, 12, 27, 3, 0, 0, 0, time.UTC)
	if got, want := sc.next(slot), slot.AddDate(0, 0, 7); !got.Equal(want) {
		t.Errorf("next on slot = %s, want %s", got, want)
	}
	if got := sc.prev(slot); !got.Equal(slot) {
		t.Errorf("prev on slot = %s, want %s", got, slot)
	}

	// other timezone
	sc, err = parseSchedule(scheduleConfig{Weekday: "monday", Time: "01:30", Timezone: "Asia/Tokyo"})
	if err != nil {
		t.Fatal(err)
	}
	// Sunday 20:00 UTC == Monday 05:00 JST, already past 01:30 JST
	now = time.Date(2026, 12, 27, 20, 0, 0, 0, time.UTC)
	if got, want := sc.next(now), time.Date(2026, 12, 27, 16, 30, 0, 0, time.UTC).AddDate(0, 0, 7); !got.Equal(want) {
		t.Errorf("tokyo next = %s, want %s", got, want)
	}
}

func TestParseScheduleErrors(t *testing.T) {
	for _, c := range []scheduleConfig{
		{Weekday: "funday", Time: "03:00", Timezone: "UTC"},
		{Weekday: "sunday", Time: "3am", Timezone: "UTC"},
		{Weekday: "sunday", Time: "03:00", Timezone: "Mars/Base"},
	} {
		if _, err := parseSchedule(c); err == nil {
			t.Errorf("expected error for %+v", c)
		}
	}
}

func TestSelectPrune(t *testing.T) {
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	files := []driveFile{
		{ID: "a", CreatedTime: base},
		{ID: "b", CreatedTime: base.Add(1 * time.Hour)},
		{ID: "c", CreatedTime: base.Add(2 * time.Hour)},
		{ID: "new", CreatedTime: base.Add(3 * time.Hour)},
	}

	ids := func(fs []driveFile) string {
		var s []string
		for _, f := range fs {
			s = append(s, f.ID)
		}
		return strings.Join(s, ",")
	}

	if got := ids(selectPrune(files, 1, "new")); got != "c,b,a" {
		t.Errorf("keep=1: deleted %q", got)
	}
	if got := ids(selectPrune(files, 3, "new")); got != "a" {
		t.Errorf("keep=3: deleted %q", got)
	}
	if got := ids(selectPrune(files, 10, "new")); got != "" {
		t.Errorf("keep=10: deleted %q", got)
	}

	// the fresh upload is kept even if its createdTime looks older
	skewed := []driveFile{
		{ID: "x", CreatedTime: base.Add(5 * time.Hour)},
		{ID: "new", CreatedTime: base},
	}
	if got := ids(selectPrune(skewed, 1, "new")); got != "x" {
		t.Errorf("skewed: deleted %q", got)
	}
}

func TestStateRoundTrip(t *testing.T) {
	dir := t.TempDir()

	st, err := loadState(dir)
	if err != nil {
		t.Fatal(err)
	}
	err = st.update(func(s *State) {
		s.RefreshToken = "rt"
		s.LastRun = &RunInfo{OK: true, SizeBytes: 42}
	})
	if err != nil {
		t.Fatal(err)
	}

	info, err := os.Stat(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("state.json mode = %v, want 0600", info.Mode().Perm())
	}

	st2, err := loadState(dir)
	if err != nil {
		t.Fatal(err)
	}
	got := st2.get()
	if got.RefreshToken != "rt" || got.LastRun == nil || got.LastRun.SizeBytes != 42 {
		t.Errorf("unexpected state: %+v", got)
	}
}

func TestWriteArchiveEncrypted(t *testing.T) {
	root := t.TempDir()
	folder := filepath.Join(root, "drive")
	if err := os.MkdirAll(filepath.Join(folder, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "sub", "a.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	dump := filepath.Join(root, "pgdump_1.sql")
	if err := os.WriteFile(dump, []byte("select 1;"), 0o644); err != nil {
		t.Fatal(err)
	}

	var enc bytes.Buffer
	if err := writeArchive(&enc, "correct horse", []string{folder}, []string{dump}); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(enc.Bytes(), []byte("hello")) || bytes.Contains(enc.Bytes(), []byte("a.txt")) {
		t.Fatal("archive does not look encrypted")
	}

	// wrong password must fail
	bad, _ := age.NewScryptIdentity("wrong")
	if _, err := age.Decrypt(bytes.NewReader(enc.Bytes()), bad); err == nil {
		t.Fatal("decrypted with a wrong password")
	}

	id, err := age.NewScryptIdentity("correct horse")
	if err != nil {
		t.Fatal(err)
	}
	r, err := age.Decrypt(bytes.NewReader(enc.Bytes()), id)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}

	zr, err := zip.NewReader(bytes.NewReader(plain), int64(len(plain)))
	if err != nil {
		t.Fatal(err)
	}
	content := map[string]string{}
	for _, f := range zr.File {
		rc, _ := f.Open()
		b, _ := io.ReadAll(rc)
		rc.Close()
		content[f.Name] = string(b)
	}
	if content[filepath.Join("drive", "sub", "a.txt")] != "hello" {
		t.Errorf("a.txt missing, got %v", content)
	}
	if content["pgdump_1.sql"] != "select 1;" {
		t.Errorf("dump missing, got %v", content)
	}
}

func TestWriteArchivePlain(t *testing.T) {
	root := t.TempDir()
	dump := filepath.Join(root, "dump.sql")
	if err := os.WriteFile(dump, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	if err := writeArchive(&buf, "", nil, []string{dump}); err != nil {
		t.Fatal(err)
	}
	if _, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len())); err != nil {
		t.Fatalf("not a zip: %v", err)
	}
}

// ---- service with fakes ----

type fakeDrive struct {
	files   []driveFile
	nextID  int
	corrupt bool
	deleted []string
	err     error
}

func (f *fakeDrive) EnsureFolder(ctx context.Context, name, cachedID string) (string, error) {
	return "folder", nil
}

func (f *fakeDrive) Upload(ctx context.Context, folderID, name string, r io.Reader) (driveFile, error) {
	if f.err != nil {
		return driveFile{}, f.err
	}
	data, _ := io.ReadAll(r)
	sum := md5.Sum(data)
	f.nextID++
	file := driveFile{
		ID:          string(rune('a' + f.nextID)),
		Name:        name,
		Size:        int64(len(data)),
		MD5:         hex.EncodeToString(sum[:]),
		CreatedTime: time.Date(2026, 1, 1, f.nextID, 0, 0, 0, time.UTC),
	}
	if f.corrupt {
		file.MD5 = "deadbeef"
	}
	f.files = append(f.files, file)
	return file, nil
}

func (f *fakeDrive) List(ctx context.Context, folderID string) ([]driveFile, error) {
	return append([]driveFile(nil), f.files...), nil
}

func (f *fakeDrive) Delete(ctx context.Context, id string) error {
	f.deleted = append(f.deleted, id)
	for i, x := range f.files {
		if x.ID == id {
			f.files = append(f.files[:i], f.files[i+1:]...)
			break
		}
	}
	return nil
}

func newTestService(t *testing.T, fd *fakeDrive, token string) (*service, *[]string) {
	t.Helper()

	config.Keep = 1
	config.DriveFolderName = "test"
	config.PublicUrl = "https://example.test"

	st, err := loadState(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		_ = st.update(func(s *State) { s.RefreshToken = token })
	}

	var sent []string
	svc := &service{
		state: st,
		newDrive: func(ctx context.Context, rt string) (driveClient, error) {
			return fd, nil
		},
		build: func(ctx context.Context, now time.Time) (*archive, error) {
			f, err := os.CreateTemp(t.TempDir(), "arch")
			if err != nil {
				return nil, err
			}
			data := []byte("archive-data")
			f.Write(data)
			f.Close()
			sum := md5.Sum(data)
			return &archive{Path: f.Name(), Name: "b.zip", Size: int64(len(data)), MD5: hex.EncodeToString(sum[:])}, nil
		},
		notify: func(text string) { sent = append(sent, text) },
		now:    time.Now,
	}
	return svc, &sent
}

func TestRunKeepsOnlyNewestBackup(t *testing.T) {
	fd := &fakeDrive{}
	svc, sent := newTestService(t, fd, "rt")

	svc.run("manual")
	svc.run("scheduled")

	if len(fd.files) != 1 || fd.files[0].ID != "c" {
		t.Fatalf("expected only the newest file, got %+v", fd.files)
	}
	last := svc.state.get().LastRun
	if last == nil || !last.OK || last.Trigger != "scheduled" {
		t.Fatalf("unexpected last run: %+v", last)
	}
	if len(*sent) != 2 || !strings.Contains((*sent)[0], "✅") {
		t.Fatalf("unexpected notifications: %v", *sent)
	}
}

func TestRunKeepN(t *testing.T) {
	fd := &fakeDrive{}
	svc, _ := newTestService(t, fd, "rt")

	config.Keep = 2
	defer func() { config.Keep = 1 }()

	svc.run("manual")
	svc.run("manual")
	svc.run("manual")

	if len(fd.files) != 2 {
		t.Fatalf("expected 2 files, got %+v", fd.files)
	}
}

func TestRunVerificationFailureKeepsOldBackup(t *testing.T) {
	fd := &fakeDrive{}
	svc, sent := newTestService(t, fd, "rt")

	svc.run("manual") // good one
	fd.corrupt = true
	svc.run("manual") // corrupted: must be removed, the good one stays

	if len(fd.files) != 1 || fd.files[0].ID != "b" {
		t.Fatalf("old backup must stay, got %+v", fd.files)
	}
	last := svc.state.get().LastRun
	if last.OK || !strings.Contains(last.Error, "verification") {
		t.Fatalf("unexpected last run: %+v", last)
	}
	if got := (*sent)[1]; !strings.Contains(got, "❌") {
		t.Fatalf("expected failure notification, got %q", got)
	}
}

func TestRunNotConnected(t *testing.T) {
	fd := &fakeDrive{}
	svc, sent := newTestService(t, fd, "")

	svc.run("scheduled")

	last := svc.state.get().LastRun
	if last.OK || last.Error != errNotConnected.Error() {
		t.Fatalf("unexpected last run: %+v", last)
	}
	if len(*sent) != 1 || !strings.Contains((*sent)[0], "FAILED") {
		t.Fatalf("unexpected notifications: %v", *sent)
	}
	if len(fd.files) != 0 {
		t.Fatal("nothing must be uploaded")
	}
}

func TestRunInvalidGrantRequiresReconnect(t *testing.T) {
	fd := &fakeDrive{}
	svc, _ := newTestService(t, fd, "rt")
	svc.newDrive = func(ctx context.Context, rt string) (driveClient, error) {
		return nil, &oauth2.RetrieveError{ErrorCode: "invalid_grant"}
	}

	svc.run("scheduled")

	st := svc.state.get()
	if st.RefreshToken != "" || !st.ReconnectNeeded {
		t.Fatalf("token must be dropped and reconnect flagged: %+v", st)
	}
	if st.LastRun.Error != errReconnect.Error() {
		t.Fatalf("unexpected error: %q", st.LastRun.Error)
	}
}

func TestStartRunIsExclusive(t *testing.T) {
	fd := &fakeDrive{}
	svc, _ := newTestService(t, fd, "rt")

	release := make(chan struct{})
	svc.newDrive = func(ctx context.Context, rt string) (driveClient, error) {
		<-release
		return fd, nil
	}

	if !svc.startRun("manual") {
		t.Fatal("first run must start")
	}
	if svc.startRun("scheduled") {
		t.Fatal("second run must be rejected while the first is running")
	}
	if !svc.isRunning() {
		t.Fatal("expected running")
	}

	close(release)
	deadline := time.Now().Add(5 * time.Second)
	for svc.isRunning() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if svc.isRunning() {
		t.Fatal("run did not finish")
	}
	if !svc.startRun("manual") {
		t.Fatal("a new run must be possible after the previous finished")
	}
	for svc.isRunning() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
}

func TestOAuthStates(t *testing.T) {
	var o oauthStates
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	o.issue("s1", now)
	o.issue("s2", now)

	if o.consume("unknown", now) {
		t.Error("unknown state accepted")
	}
	if !o.consume("s1", now.Add(time.Minute)) {
		t.Error("valid state rejected")
	}
	if o.consume("s1", now.Add(time.Minute)) {
		t.Error("state must be one-time")
	}
	if o.consume("s2", now.Add(oauthStateTTL+time.Second)) {
		t.Error("expired state accepted")
	}
}

func TestRunMessage(t *testing.T) {
	config.PublicUrl = "https://polyine.com"

	ok := runMessage(RunInfo{OK: true, Trigger: "scheduled", SizeBytes: 5 << 20, DurationSec: 61, DriveURL: "https://drive/x"})
	for _, want := range []string{"polyine.com", "scheduled", "5.0 MiB", "1m1s", "https://drive/x"} {
		if !strings.Contains(ok, want) {
			t.Errorf("success message %q lacks %q", ok, want)
		}
	}

	fail := runMessage(RunInfo{Trigger: "manual", Error: "boom"})
	if !strings.Contains(fail, "FAILED") || !strings.Contains(fail, "boom") {
		t.Errorf("bad failure message %q", fail)
	}
}
