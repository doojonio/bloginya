package main

import (
	"net/http"

	"github.com/gin-gonic/gin"
	log "github.com/sirupsen/logrus"
)

func main() {
	loadConfig()

	sched, err := parseSchedule(config.Schedule)
	if err != nil {
		panic("error in config: " + err.Error())
	}

	state, err := loadState(config.StateDir)
	if err != nil {
		panic("error loading state: " + err.Error())
	}

	if !googleConfigured() {
		log.Warn("google.clientId / google.clientSecret are not set: Google Drive cannot be connected")
	}
	if config.EncryptionPassword == "" {
		log.Warn("encryptionPassword is empty: backups are uploaded UNENCRYPTED")
	}

	svc := newService(state, sched)

	go logStartUsers()
	go svc.schedulerLoop()

	r := gin.Default()

	r.GET("/api/backups/ping", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{
			"message": "pong",
		})
	})

	r.GET("/api/backups/status", svc.handleStatus)
	r.GET("/api/backups/google/connect", svc.handleConnect)
	r.GET("/api/backups/google/callback", svc.handleCallback)

	r.POST("/api/backups/run", sameOriginOnly(), svc.handleRun)
	r.POST("/api/backups/google/disconnect", sameOriginOnly(), svc.handleDisconnect)

	r.Run()
}
