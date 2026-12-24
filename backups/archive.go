package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"filippo.io/age"
	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
	log "github.com/sirupsen/logrus"
)

type archive struct {
	Path string
	Name string
	Size int64
	MD5  string
}

// buildArchive creates <tmp>/backup_*.zip[.age] with config.Paths and a fresh pg_dump.
// The caller must remove archive.Path.
func buildArchive(ctx context.Context, now time.Time) (*archive, error) {
	dumpPath, err := createDatabaseDump(ctx)
	if err != nil {
		return nil, fmt.Errorf("database dump: %w", err)
	}
	defer os.Remove(dumpPath)

	ext := ".zip"
	if config.EncryptionPassword != "" {
		ext = ".zip.age"
	}

	f, err := os.CreateTemp("", "backup_*"+ext)
	if err != nil {
		return nil, err
	}

	ok := false
	defer func() {
		f.Close()
		if !ok {
			os.Remove(f.Name())
		}
	}()

	hash := md5.New()
	if err := writeArchive(io.MultiWriter(f, hash), config.EncryptionPassword, config.Paths, []string{dumpPath}); err != nil {
		return nil, err
	}

	if err := f.Close(); err != nil {
		return nil, err
	}
	info, err := os.Stat(f.Name())
	if err != nil {
		return nil, err
	}

	ok = true
	return &archive{
		Path: f.Name(),
		Name: "bloginya-backup-" + now.UTC().Format("2006-01-02_1504") + ext,
		Size: info.Size(),
		MD5:  hex.EncodeToString(hash.Sum(nil)),
	}, nil
}

// writeArchive streams zip(folders + files) to out. If password is not empty the
// zip is encrypted with age (scrypt passphrase mode) on the fly.
func writeArchive(out io.Writer, password string, folders []string, files []string) error {
	var sink = out
	var enc io.WriteCloser

	if password != "" {
		recipient, err := age.NewScryptRecipient(password)
		if err != nil {
			return err
		}
		enc, err = age.Encrypt(out, recipient)
		if err != nil {
			return err
		}
		sink = enc
	}

	zipWriter := zip.NewWriter(sink)

	for _, path := range folders {
		log.Infof("Working on %s", path)
		if err := zipFolder(path, zipWriter); err != nil {
			return fmt.Errorf("zip %s: %w", path, err)
		}
	}

	for _, path := range files {
		if err := addFileToZip(zipWriter, path); err != nil {
			return fmt.Errorf("zip %s: %w", path, err)
		}
	}

	if err := zipWriter.Close(); err != nil {
		return err
	}

	if enc != nil {
		return enc.Close()
	}
	return nil
}

func addFileToZip(zipWriter *zip.Writer, fileName string) error {
	fileToZip, err := os.Open(fileName)
	if err != nil {
		return err
	}
	defer fileToZip.Close()

	info, err := fileToZip.Stat()
	if err != nil {
		return err
	}

	header, err := zip.FileInfoHeader(info)
	if err != nil {
		return err
	}
	header.Name = filepath.Base(fileName)
	header.Method = zip.Deflate

	writer, err := zipWriter.CreateHeader(header)
	if err != nil {
		return err
	}
	_, err = io.Copy(writer, fileToZip)
	return err
}

func zipFolder(source string, zipWriter *zip.Writer) error {
	baseFolder := filepath.Base(source)

	return filepath.Walk(source, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			if errors.Is(err, os.ErrNotExist) && path != source {
				log.Warnf("%s vanished during backup; skip", path)
				return nil
			}
			return err
		}
		if path == source {
			return nil
		}

		header, err := zip.FileInfoHeader(info)
		if err != nil {
			return err
		}
		header.Name = filepath.Join(baseFolder, strings.TrimPrefix(path, source))

		if info.IsDir() {
			header.Name += "/"
			_, err = zipWriter.CreateHeader(header)
			return err
		}

		stat, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if stat.Mode()&os.ModeSymlink != 0 {
			log.Infof("found symlink %s ; skip", path)
			return nil
		}

		file, err := os.Open(path)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				log.Warnf("%s vanished during backup; skip", path)
				return nil
			}
			return err
		}
		defer file.Close()

		writer, err := zipWriter.CreateHeader(header)
		if err != nil {
			return err
		}

		_, err = io.Copy(writer, file)
		return err
	})
}

// limitedBuffer keeps only the first N bytes written to it.
type limitedBuffer struct {
	buf bytes.Buffer
	max int
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	if room := l.max - l.buf.Len(); room > 0 {
		l.buf.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

func createDatabaseDump(ctx context.Context) (string, error) {
	apiClient, err := client.NewClientWithOpts(client.FromEnv, client.WithAPIVersionNegotiation())
	if err != nil {
		return "", err
	}
	defer apiClient.Close()

	opts := container.ExecOptions{
		User:         "postgres",
		Cmd:          []string{"pg_dump", "-U", "postgres", "-d", config.DBName},
		AttachStdout: true,
		AttachStderr: true,
	}

	resp, err := apiClient.ContainerExecCreate(ctx, config.Container, opts)
	if err != nil {
		return "", err
	}

	attachResp, err := apiClient.ContainerExecAttach(ctx, resp.ID, container.ExecAttachOptions{})
	if err != nil {
		return "", err
	}
	defer attachResp.Close()

	file, err := os.CreateTemp("", "pgdump_*.sql")
	if err != nil {
		return "", err
	}
	fail := func(err error) (string, error) {
		file.Close()
		os.Remove(file.Name())
		return "", err
	}

	stderr := &limitedBuffer{max: 2048}
	if _, err = stdcopy.StdCopy(file, stderr, attachResp.Reader); err != nil {
		return fail(err)
	}

	inspectResp, err := apiClient.ContainerExecInspect(ctx, resp.ID)
	if err != nil {
		return fail(err)
	}
	log.Infof("pg_dump exit code: %d", inspectResp.ExitCode)

	if inspectResp.ExitCode != 0 {
		return fail(fmt.Errorf("pg_dump exited with code %d: %s", inspectResp.ExitCode, strings.TrimSpace(stderr.buf.String())))
	}

	if err := file.Close(); err != nil {
		os.Remove(file.Name())
		return "", err
	}

	return file.Name(), nil
}
