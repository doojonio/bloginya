package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
	log "github.com/sirupsen/logrus"
)

// sendTelegram sends a text message to every configured user. Failures are
// only logged: a broken notification must never fail the backup.
func sendTelegram(text string) {
	if config.BotAPIKey == "" || len(config.BackupUsers) == 0 {
		return
	}

	b, err := bot.New(config.BotAPIKey)
	if err != nil {
		log.Errorf("failed to create telegram bot: %s", err)
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	for _, userID := range config.BackupUsers {
		if _, err := b.SendMessage(ctx, &bot.SendMessageParams{ChatID: userID, Text: text}); err != nil {
			log.Errorf("failed to notify %d: %s", userID, err)
			continue
		}
		log.Infof("notified %d", userID)
	}
}

// logStartUsers logs who sent /start to the bot: that is how chat ids for
// backup_users are discovered.
func logStartUsers() {
	if config.BotAPIKey == "" {
		return
	}

	b, err := bot.New(config.BotAPIKey)
	if err != nil {
		log.Errorf("failed to create telegram bot for /start logger: %s", err)
		return
	}

	b.RegisterHandler(bot.HandlerTypeMessageText, "/start", bot.MatchTypePrefix, func(ctx context.Context, b *bot.Bot, update *models.Update) {
		from := update.Message.From
		log.Infof("/start from id=%d username=%q name=%q", from.ID, from.Username, from.FirstName)
	})

	b.Start(context.Background())
}

func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

func truncate(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "..."
}

func runMessage(info RunInfo) string {
	site := strings.TrimPrefix(strings.TrimPrefix(config.PublicUrl, "https://"), "http://")
	took := (time.Duration(info.DurationSec * float64(time.Second))).Round(time.Second)

	var sb strings.Builder
	if info.OK {
		fmt.Fprintf(&sb, "✅ Backup of %s done (%s)\nSize: %s, took %s", site, info.Trigger, humanBytes(info.SizeBytes), took)
		if info.DriveURL != "" {
			fmt.Fprintf(&sb, "\n%s", info.DriveURL)
		}
		if info.Warning != "" {
			fmt.Fprintf(&sb, "\n⚠️ %s", truncate(info.Warning, 500))
		}
	} else {
		fmt.Fprintf(&sb, "❌ Backup of %s FAILED (%s)\n%s", site, info.Trigger, truncate(info.Error, 800))
	}

	return sb.String()
}
