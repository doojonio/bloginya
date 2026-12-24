package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/gin-gonic/gin"
	log "github.com/sirupsen/logrus"
)

// requireOwner answers 401/403/500 and returns false unless the request comes
// from the blog owner (checked by the main backend via the policy endpoint).
func (s *service) requireOwner(c *gin.Context) bool {
	sid, err := c.Cookie("sid")
	if err != nil || sid == "" {
		c.AbortWithStatus(http.StatusUnauthorized)
		return false
	}

	isAllowed, err := isAllowedToBackup(sid)
	if err != nil {
		log.Error(err)
		c.AbortWithStatus(http.StatusInternalServerError)
		return false
	}

	if !isAllowed {
		c.AbortWithStatus(http.StatusForbidden)
		return false
	}

	return true
}

// sameOriginOnly rejects cross-site POSTs (the session cookie alone is not CSRF protection).
func sameOriginOnly() gin.HandlerFunc {
	return func(c *gin.Context) {
		origin := c.GetHeader("Origin")
		if origin == "" {
			c.Next()
			return
		}

		pub, err := url.Parse(config.PublicUrl)
		if err != nil || origin != pub.Scheme+"://"+pub.Host {
			c.AbortWithStatus(http.StatusForbidden)
			return
		}
		c.Next()
	}
}

func (s *service) handleStatus(c *gin.Context) {
	if !s.requireOwner(c) {
		return
	}

	st := s.state.get()
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, gin.H{
		"connected":       st.RefreshToken != "",
		"reconnectNeeded": st.ReconnectNeeded,
		"accountEmail":    st.AccountEmail,
		"running":         s.isRunning(),
		"lastRun":         st.LastRun,
		"nextRun":         s.sched.next(s.now()),
	})
}

func (s *service) handleRun(c *gin.Context) {
	if !s.requireOwner(c) {
		return
	}

	if s.state.get().RefreshToken == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": errNotConnected.Error()})
		return
	}

	if !s.startRun("manual") {
		c.JSON(http.StatusConflict, gin.H{"error": "a backup is already running"})
		return
	}

	c.Status(http.StatusAccepted)
}

func (s *service) handleDisconnect(c *gin.Context) {
	if !s.requireOwner(c) {
		return
	}

	if s.isRunning() {
		c.JSON(http.StatusConflict, gin.H{"error": "a backup is running"})
		return
	}

	st := s.state.get()
	if st.RefreshToken != "" {
		if err := revokeToken(st.RefreshToken); err != nil {
			log.Warnf("failed to revoke google token: %s", err)
		}
	}

	err := s.state.update(func(st *State) {
		st.RefreshToken = ""
		st.AccountEmail = ""
		st.FolderID = ""
		st.ReconnectNeeded = false
	})
	if err != nil {
		log.Error(err)
		c.Status(http.StatusInternalServerError)
		return
	}

	log.Info("google drive disconnected")
	c.Status(http.StatusNoContent)
}

func isAllowedToBackup(sid string) (bool, error) {
	client := &http.Client{Timeout: 15 * time.Second}
	req, err := http.NewRequest("GET", config.PolicyUrl+"/can_backup", nil)
	if err != nil {
		return false, fmt.Errorf("failed to create request: %w", err)
	}
	req.AddCookie(&http.Cookie{Name: "sid", Value: sid})

	resp, err := client.Do(req)
	if err != nil {
		return false, fmt.Errorf("failed to get policy: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return false, nil
	}

	if resp.StatusCode != http.StatusOK {
		return false, fmt.Errorf("policy service returned non-200 status code: %d", resp.StatusCode)
	}

	var result = struct {
		Authorized int `json:"authorized"`
	}{}
	err = json.NewDecoder(resp.Body).Decode(&result)
	if err != nil {
		return false, fmt.Errorf("failed to decode policy response: %w", err)
	}

	return result.Authorized == 1, nil
}
