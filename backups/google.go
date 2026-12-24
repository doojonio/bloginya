package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	log "github.com/sirupsen/logrus"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
	"google.golang.org/api/drive/v3"
)

const (
	oauthStateCookie = "backups_oauth_state"
	oauthCookiePath  = "/api/backups/google"
	adminPage        = "/admin"
)

func oauthConfig() *oauth2.Config {
	return &oauth2.Config{
		ClientID:     config.Google.ClientID,
		ClientSecret: config.Google.ClientSecret,
		Endpoint:     google.Endpoint,
		RedirectURL:  config.PublicUrl + "/api/backups/google/callback",
		Scopes:       []string{drive.DriveFileScope, "https://www.googleapis.com/auth/userinfo.email"},
	}
}

func googleConfigured() bool {
	return config.Google.ClientID != "" && config.Google.ClientSecret != ""
}

func randomToken() (string, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func isHTTPS() bool {
	return strings.HasPrefix(config.PublicUrl, "https://")
}

const oauthStateTTL = 10 * time.Minute

// oauthStates remembers the states handed out by handleConnect (only the owner
// gets one). The callback cannot rely on the session cookie: the backend sets
// it with SameSite=Strict, so the browser does not send it on the navigation
// coming back from accounts.google.com. A valid, unused state proves that this
// browser passed the owner check a moment ago.
type oauthStates struct {
	mu sync.Mutex
	m  map[string]time.Time
}

func (o *oauthStates) issue(state string, now time.Time) {
	o.mu.Lock()
	defer o.mu.Unlock()

	if o.m == nil {
		o.m = map[string]time.Time{}
	}
	for k, exp := range o.m {
		if now.After(exp) {
			delete(o.m, k)
		}
	}
	o.m[state] = now.Add(oauthStateTTL)
}

// consume returns true once per issued, unexpired state.
func (o *oauthStates) consume(state string, now time.Time) bool {
	o.mu.Lock()
	defer o.mu.Unlock()

	exp, ok := o.m[state]
	delete(o.m, state)
	return ok && !now.After(exp)
}

// finishPage ends the OAuth flow. It is a page that navigates on its own rather
// than an HTTP redirect: a redirect keeps the cross-site origin of the
// navigation, so the SameSite=Strict session cookie would not be sent to /admin.
func finishPage(c *gin.Context, result string) {
	target := adminPage + "?backup_connect=" + result
	c.Header("Cache-Control", "no-store")
	c.Data(http.StatusOK, "text/html; charset=utf-8", []byte(
		`<!doctype html><meta charset="utf-8"><title>Google Drive</title>`+
			`<meta http-equiv="refresh" content="0;url=`+target+`">`+
			`<script>location.replace("`+target+`")</script>`+
			`<a href="`+target+`">Continue</a>`))
}

// handleConnect sends the owner to the Google consent screen.
func (s *service) handleConnect(c *gin.Context) {
	if !s.requireOwner(c) {
		return
	}
	if !googleConfigured() {
		c.String(http.StatusServiceUnavailable, "google oauth is not configured")
		return
	}

	state, err := randomToken()
	if err != nil {
		log.Error(err)
		c.Status(http.StatusInternalServerError)
		return
	}

	s.oauthStates.issue(state, s.now())
	c.SetSameSite(http.SameSiteLaxMode)
	c.SetCookie(oauthStateCookie, state, 600, oauthCookiePath, "", isHTTPS(), true)

	// offline + consent: Google returns a refresh token on every authorization.
	authURL := oauthConfig().AuthCodeURL(state,
		oauth2.AccessTypeOffline,
		oauth2.SetAuthURLParam("prompt", "consent"),
	)
	c.Redirect(http.StatusFound, authURL)
}

// handleCallback finishes the OAuth flow and stores the refresh token.
// It is authorized by the one-time state issued in handleConnect (see oauthStates),
// not by the session cookie.
func (s *service) handleCallback(c *gin.Context) {
	redirect := func(result string) { finishPage(c, result) }

	cookie, cookieErr := c.Cookie(oauthStateCookie)
	c.SetSameSite(http.SameSiteLaxMode)
	c.SetCookie(oauthStateCookie, "", -1, oauthCookiePath, "", isHTTPS(), true)

	state := c.Query("state")
	if cookieErr != nil || cookie == "" || subtle.ConstantTimeCompare([]byte(cookie), []byte(state)) != 1 ||
		!s.oauthStates.consume(state, s.now()) {
		c.String(http.StatusBadRequest, "invalid oauth state")
		return
	}

	if e := c.Query("error"); e != "" {
		log.Warnf("google oauth denied: %s", e)
		redirect("denied")
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 30*time.Second)
	defer cancel()

	cfg := oauthConfig()
	token, err := cfg.Exchange(ctx, c.Query("code"))
	if err != nil {
		log.Errorf("google oauth exchange failed: %s", err)
		redirect("failed")
		return
	}

	// The consent screen lets the user untick individual permissions.
	granted, _ := token.Extra("scope").(string)
	if !strings.Contains(granted, drive.DriveFileScope) {
		log.Warnf("google drive permission was not granted (scope=%q)", granted)
		redirect("denied")
		return
	}

	if token.RefreshToken == "" {
		log.Error("google did not return a refresh token")
		redirect("failed")
		return
	}

	email, err := fetchEmail(ctx, cfg, token)
	if err != nil {
		log.Warnf("could not fetch google account email: %s", err)
	}

	err = s.state.update(func(st *State) {
		st.RefreshToken = token.RefreshToken
		st.AccountEmail = email
		st.FolderID = "" // possibly another account than before
		st.ReconnectNeeded = false
	})
	if err != nil {
		log.Errorf("failed to save state: %s", err)
		redirect("failed")
		return
	}

	log.Infof("google drive connected (%s)", email)
	redirect("ok")
}

func fetchEmail(ctx context.Context, cfg *oauth2.Config, token *oauth2.Token) (string, error) {
	resp, err := cfg.Client(ctx, token).Get("https://www.googleapis.com/oauth2/v2/userinfo")
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("userinfo returned %d", resp.StatusCode)
	}

	var info struct {
		Email string `json:"email"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&info); err != nil {
		return "", err
	}
	return info.Email, nil
}

func revokeToken(token string) error {
	hc := &http.Client{Timeout: 15 * time.Second}
	resp, err := hc.PostForm("https://oauth2.googleapis.com/revoke", url.Values{"token": {token}})
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("revoke returned %d", resp.StatusCode)
	}
	return nil
}
