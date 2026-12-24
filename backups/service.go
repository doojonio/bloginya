package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	log "github.com/sirupsen/logrus"
)

var (
	errNotConnected = errors.New("Google Drive is not connected: open /admin and click \"Connect Google Drive\"")
	errReconnect    = errors.New("Google access expired or was revoked: open /admin and reconnect Google Drive")
)

const runTimeout = 6 * time.Hour

type service struct {
	state *stateStore
	sched schedule

	// replaceable in tests
	newDrive func(ctx context.Context, refreshToken string) (driveClient, error)
	build    func(ctx context.Context, now time.Time) (*archive, error)
	notify   func(text string)
	now      func() time.Time

	oauthStates oauthStates

	mu      sync.Mutex
	running bool
}

func newService(state *stateStore, sched schedule) *service {
	return &service{
		state:    state,
		sched:    sched,
		newDrive: newGoogleDrive,
		build:    buildArchive,
		notify:   sendTelegram,
		now:      time.Now,
	}
}

func (s *service) isRunning() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.running
}

// startRun launches a backup in the background. It returns false if one is
// already in progress, so the button and the schedule never overlap.
func (s *service) startRun(trigger string) bool {
	s.mu.Lock()
	if s.running {
		s.mu.Unlock()
		return false
	}
	s.running = true
	s.mu.Unlock()

	go func() {
		defer func() {
			s.mu.Lock()
			s.running = false
			s.mu.Unlock()
		}()
		s.run(trigger)
	}()

	return true
}

// run executes one backup, records the result in the state and notifies.
func (s *service) run(trigger string) {
	started := s.now()
	info := RunInfo{At: started, Trigger: trigger}

	log.Infof("backup started (%s)", trigger)

	ctx, cancel := context.WithTimeout(context.Background(), runTimeout)
	defer cancel()

	err := s.safeExecute(ctx, &info)

	info.DurationSec = s.now().Sub(started).Seconds()
	info.OK = err == nil
	if err != nil {
		info.Error = err.Error()
		log.Errorf("backup failed (%s): %s", trigger, err)
	} else {
		log.Infof("backup finished (%s): %d bytes in %.0fs", trigger, info.SizeBytes, info.DurationSec)
	}

	if err := s.state.update(func(st *State) { st.LastRun = &info }); err != nil {
		log.Errorf("failed to save state: %s", err)
	}

	s.notify(runMessage(info))
}

func (s *service) safeExecute(ctx context.Context, info *RunInfo) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v", r)
		}
	}()
	return s.execute(ctx, info)
}

func (s *service) execute(ctx context.Context, info *RunInfo) error {
	st := s.state.get()
	if st.RefreshToken == "" {
		if st.ReconnectNeeded {
			return errReconnect
		}
		return errNotConnected
	}

	dc, err := s.newDrive(ctx, st.RefreshToken)
	if err != nil {
		return s.driveError("connecting to Google Drive", err)
	}

	arch, err := s.build(ctx, s.now())
	if err != nil {
		return fmt.Errorf("building archive: %w", err)
	}
	defer os.Remove(arch.Path)
	info.SizeBytes = arch.Size

	folderID, err := dc.EnsureFolder(ctx, config.DriveFolderName, st.FolderID)
	if err != nil {
		return s.driveError("preparing Drive folder", err)
	}
	if folderID != st.FolderID {
		if err := s.state.update(func(st *State) { st.FolderID = folderID }); err != nil {
			log.Warnf("failed to save folder id: %s", err)
		}
	}

	file, err := os.Open(arch.Path)
	if err != nil {
		return err
	}
	uploaded, err := dc.Upload(ctx, folderID, arch.Name, file)
	file.Close()
	if err != nil {
		return s.driveError("uploading to Google Drive", err)
	}

	if uploaded.Size != arch.Size || !strings.EqualFold(uploaded.MD5, arch.MD5) {
		if err := dc.Delete(ctx, uploaded.ID); err != nil {
			log.Warnf("failed to delete the corrupted upload %s: %s", uploaded.ID, err)
		}
		return fmt.Errorf("upload verification failed: local size=%d md5=%s, drive size=%d md5=%s",
			arch.Size, arch.MD5, uploaded.Size, uploaded.MD5)
	}
	info.DriveURL = uploaded.WebViewLink

	// The new backup is safely uploaded, drop the old ones.
	files, err := dc.List(ctx, folderID)
	if err != nil {
		info.Warning = "could not list old backups: " + err.Error()
		return nil
	}

	var failed []string
	for _, old := range selectPrune(files, config.Keep, uploaded.ID) {
		if err := dc.Delete(ctx, old.ID); err != nil {
			log.Warnf("failed to delete old backup %s (%s): %s", old.Name, old.ID, err)
			failed = append(failed, old.Name)
			continue
		}
		log.Infof("deleted old backup %s", old.Name)
	}
	if len(failed) > 0 {
		info.Warning = "could not delete old backups: " + strings.Join(failed, ", ")
	}

	return nil
}

func (s *service) driveError(step string, err error) error {
	if isInvalidGrant(err) {
		if uerr := s.state.update(func(st *State) {
			st.RefreshToken = ""
			st.ReconnectNeeded = true
		}); uerr != nil {
			log.Errorf("failed to save state: %s", uerr)
		}
		return errReconnect
	}
	return fmt.Errorf("%s: %w", step, err)
}

// schedulerLoop runs weekly backups. A slot missed while the service was down
// is made up for shortly after start (once).
func (s *service) schedulerLoop() {
	time.Sleep(time.Minute)

	if last := s.state.get().LastRun; last != nil && last.At.Before(s.sched.prev(s.now())) {
		log.Info("missed a scheduled backup, running it now")
		s.startRun("scheduled")
	}

	for {
		next := s.sched.next(s.now())
		log.Infof("next scheduled backup: %s", next)
		time.Sleep(time.Until(next))

		if !s.startRun("scheduled") {
			log.Warn("scheduled backup skipped: another one is running")
		}
		// make sure we do not hit the same slot twice
		time.Sleep(time.Second)
	}
}
