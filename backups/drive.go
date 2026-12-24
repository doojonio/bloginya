package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"golang.org/x/oauth2"
	"google.golang.org/api/drive/v3"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/option"
)

type driveFile struct {
	ID          string
	Name        string
	Size        int64
	MD5         string
	CreatedTime time.Time
	WebViewLink string
}

// driveClient is the small part of Google Drive the backup job needs.
type driveClient interface {
	// EnsureFolder returns the id of the backup folder, creating it when needed.
	// cachedID is the id remembered from a previous run, may be empty.
	EnsureFolder(ctx context.Context, name, cachedID string) (string, error)
	Upload(ctx context.Context, folderID, name string, r io.Reader) (driveFile, error)
	List(ctx context.Context, folderID string) ([]driveFile, error)
	Delete(ctx context.Context, id string) error
}

const (
	folderMime = "application/vnd.google-apps.folder"
	fileFields = "id, name, size, md5Checksum, createdTime, webViewLink"
)

type googleDrive struct {
	svc *drive.Service
}

// newGoogleDrive builds a client from the stored refresh token. The token is
// refreshed right away, so a revoked/expired grant is reported (invalid_grant)
// before we spend time building the archive.
func newGoogleDrive(ctx context.Context, refreshToken string) (driveClient, error) {
	ts := oauthConfig().TokenSource(ctx, &oauth2.Token{RefreshToken: refreshToken})
	if _, err := ts.Token(); err != nil {
		return nil, err
	}

	svc, err := drive.NewService(ctx, option.WithTokenSource(ts))
	if err != nil {
		return nil, err
	}

	return &googleDrive{svc: svc}, nil
}

func isInvalidGrant(err error) bool {
	var re *oauth2.RetrieveError
	return errors.As(err, &re) && re.ErrorCode == "invalid_grant"
}

func toDriveFile(f *drive.File) driveFile {
	created, _ := time.Parse(time.RFC3339, f.CreatedTime)
	return driveFile{
		ID:          f.Id,
		Name:        f.Name,
		Size:        f.Size,
		MD5:         f.Md5Checksum,
		CreatedTime: created,
		WebViewLink: f.WebViewLink,
	}
}

func escapeQuery(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	return strings.ReplaceAll(s, `'`, `\'`)
}

func (g *googleDrive) EnsureFolder(ctx context.Context, name, cachedID string) (string, error) {
	if cachedID != "" {
		f, err := g.svc.Files.Get(cachedID).Fields("id, trashed").Context(ctx).Do()
		var gerr *googleapi.Error
		switch {
		case err == nil && !f.Trashed:
			return f.Id, nil
		case err == nil, errors.As(err, &gerr) && gerr.Code == http.StatusNotFound:
			// trashed or gone: look for another one / create
		default:
			return "", err
		}
	}

	q := fmt.Sprintf("mimeType = '%s' and name = '%s' and trashed = false", folderMime, escapeQuery(name))
	list, err := g.svc.Files.List().Q(q).Fields("files(id)").PageSize(1).Context(ctx).Do()
	if err != nil {
		return "", err
	}
	if len(list.Files) > 0 {
		return list.Files[0].Id, nil
	}

	f, err := g.svc.Files.Create(&drive.File{Name: name, MimeType: folderMime}).Fields("id").Context(ctx).Do()
	if err != nil {
		return "", err
	}
	return f.Id, nil
}

func (g *googleDrive) Upload(ctx context.Context, folderID, name string, r io.Reader) (driveFile, error) {
	f, err := g.svc.Files.
		Create(&drive.File{Name: name, Parents: []string{folderID}}).
		Media(r, googleapi.ChunkSize(16<<20), googleapi.ContentType("application/octet-stream")).
		Fields(fileFields).
		Context(ctx).
		Do()
	if err != nil {
		return driveFile{}, err
	}
	return toDriveFile(f), nil
}

func (g *googleDrive) List(ctx context.Context, folderID string) ([]driveFile, error) {
	var res []driveFile

	call := g.svc.Files.List().
		Q(fmt.Sprintf("'%s' in parents and trashed = false", escapeQuery(folderID))).
		Fields("nextPageToken, files(" + fileFields + ")").
		PageSize(100).
		Context(ctx)

	err := call.Pages(ctx, func(p *drive.FileList) error {
		for _, f := range p.Files {
			res = append(res, toDriveFile(f))
		}
		return nil
	})

	return res, err
}

func (g *googleDrive) Delete(ctx context.Context, id string) error {
	return g.svc.Files.Delete(id).Context(ctx).Do()
}

// selectPrune returns the files to delete so that at most keep files remain.
// The file with id keepID (the one just uploaded) is always kept, the rest of
// the slots go to the newest files.
func selectPrune(files []driveFile, keep int, keepID string) []driveFile {
	if keep < 1 {
		keep = 1
	}

	sorted := append([]driveFile(nil), files...)
	sort.SliceStable(sorted, func(i, j int) bool {
		return sorted[i].CreatedTime.After(sorted[j].CreatedTime)
	})

	var toDelete []driveFile
	slots := keep - 1 // one slot is taken by keepID
	for _, f := range sorted {
		if f.ID == keepID {
			continue
		}
		if slots > 0 {
			slots--
			continue
		}
		toDelete = append(toDelete, f)
	}

	return toDelete
}
