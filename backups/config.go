package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"
	_ "time/tzdata" // the alpine image has no tzdata, schedule.timezone must still work
)

type googleConfig struct {
	ClientID     string `json:"clientId"`
	ClientSecret string `json:"clientSecret"`
}

type scheduleConfig struct {
	Weekday  string `json:"weekday"`
	Time     string `json:"time"`
	Timezone string `json:"timezone"`
}

type appConfig struct {
	Paths     []string `json:"paths"`
	PolicyUrl string   `json:"policyUrl"`
	Container string   `json:"databaseContainer"`
	DBName    string   `json:"databaseName"` // the database pg_dump dumps, default "postgres"

	// Telegram is used for notifications only.
	BackupUsers []int64 `json:"backup_users"`
	BotAPIKey   string  `json:"bot_apikey"`

	StateDir           string         `json:"stateDir"`
	PublicUrl          string         `json:"publicUrl"`
	Google             googleConfig   `json:"google"`
	DriveFolderName    string         `json:"driveFolderName"`
	Keep               int            `json:"keep"`
	EncryptionPassword string         `json:"encryptionPassword"`
	Schedule           scheduleConfig `json:"schedule"`
}

var config appConfig

func loadConfig() {
	configFile, err := os.Open("backups.json")
	if err != nil {
		panic("error opening config: " + err.Error())
	}

	defer configFile.Close()

	if err = json.NewDecoder(configFile).Decode(&config); err != nil {
		panic("error parsing config: " + err.Error())
	}

	config.applyDefaults()
}

func (c *appConfig) applyDefaults() {
	if c.DBName == "" {
		c.DBName = "postgres"
	}
	if c.StateDir == "" {
		c.StateDir = "data"
	}
	if c.PublicUrl == "" {
		c.PublicUrl = "http://localhost:4200"
	}
	c.PublicUrl = strings.TrimRight(c.PublicUrl, "/")
	if c.DriveFolderName == "" {
		c.DriveFolderName = "bloginya-backups"
	}
	if c.Keep < 1 {
		c.Keep = 1
	}
	if c.Schedule.Weekday == "" {
		c.Schedule.Weekday = "sunday"
	}
	if c.Schedule.Time == "" {
		c.Schedule.Time = "03:00"
	}
	if c.Schedule.Timezone == "" {
		c.Schedule.Timezone = "UTC"
	}
}

type schedule struct {
	weekday time.Weekday
	hour    int
	min     int
	loc     *time.Location
}

var weekdays = map[string]time.Weekday{
	"sunday":    time.Sunday,
	"monday":    time.Monday,
	"tuesday":   time.Tuesday,
	"wednesday": time.Wednesday,
	"thursday":  time.Thursday,
	"friday":    time.Friday,
	"saturday":  time.Saturday,
}

func parseSchedule(c scheduleConfig) (schedule, error) {
	wd, ok := weekdays[strings.ToLower(strings.TrimSpace(c.Weekday))]
	if !ok {
		return schedule{}, fmt.Errorf("schedule.weekday: unknown weekday %q", c.Weekday)
	}

	t, err := time.Parse("15:04", c.Time)
	if err != nil {
		return schedule{}, fmt.Errorf("schedule.time: expected HH:MM, got %q", c.Time)
	}

	loc, err := time.LoadLocation(c.Timezone)
	if err != nil {
		return schedule{}, fmt.Errorf("schedule.timezone: %w", err)
	}

	return schedule{weekday: wd, hour: t.Hour(), min: t.Minute(), loc: loc}, nil
}

func (sc schedule) slotOn(base time.Time, dayOffset int) time.Time {
	b := base.In(sc.loc)
	return time.Date(b.Year(), b.Month(), b.Day()+dayOffset, sc.hour, sc.min, 0, 0, sc.loc)
}

// next returns the first slot strictly after now.
func (sc schedule) next(now time.Time) time.Time {
	for i := 0; i <= 7; i++ {
		if c := sc.slotOn(now, i); c.Weekday() == sc.weekday && c.After(now) {
			return c
		}
	}
	panic("unreachable: no schedule slot within a week")
}

// prev returns the latest slot that is not after now.
func (sc schedule) prev(now time.Time) time.Time {
	for i := 0; i <= 7; i++ {
		if c := sc.slotOn(now, -i); c.Weekday() == sc.weekday && !c.After(now) {
			return c
		}
	}
	panic("unreachable: no schedule slot within a week")
}
