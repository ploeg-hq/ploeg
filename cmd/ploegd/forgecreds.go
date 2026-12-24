package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/forgebroker"
)

type forgeCredentialEnv struct {
	url, sharedToken, bot, botPassword, adminToken string
}

const forgeStartCheckTimeout = 30 * time.Second

func forgeCredentials(ctx context.Context, log *slog.Logger) (forgebroker.Broker, forgebroker.Sweeper, error) {
	return forgeCredentialsFrom(ctx, log, forgeCredentialEnv{
		url:         os.Getenv("PLOEG_FORGEJO_URL"),
		sharedToken: os.Getenv("PLOEG_FORGEJO_TOKEN"),
		bot:         os.Getenv("PLOEG_FORGEJO_BOT"),
		botPassword: os.Getenv("PLOEG_FORGEJO_BOT_PASSWORD"),
		adminToken:  os.Getenv("PLOEG_FORGEJO_ADMIN_TOKEN"),
	})
}

func forgeCredentialsFrom(ctx context.Context, log *slog.Logger, env forgeCredentialEnv) (forgebroker.Broker, forgebroker.Sweeper, error) {
	if env.botPassword == "" {
		if env.adminToken != "" {
			log.Warn("PLOEG_FORGEJO_ADMIN_TOKEN is ignored: Forgejo creates access tokens only for a user signed in with a password; " +
				"set PLOEG_FORGEJO_BOT_PASSWORD (chart executor.forgejo.botPasswordSecret) to mint per-run forge credentials")
		}
		log.Info("per-run forge credentials disabled (PLOEG_FORGEJO_BOT_PASSWORD unset)")
		return forgebroker.Static{Token: env.sharedToken}, nil, nil
	}
	bot := env.bot
	if bot == "" {
		bot = "agent-builder"
	}
	fb := &forgebroker.Forgejo{BaseURL: trimSlash(env.url), Bot: bot, Password: env.botPassword}
	startCtx, cancel := context.WithTimeout(ctx, forgeStartCheckTimeout)
	defer cancel()
	version, err := fb.RequireRepositoryTokens(startCtx)
	if err != nil {
		return nil, nil, fmt.Errorf("per-run forge credentials (PLOEG_FORGEJO_BOT_PASSWORD is set): %w", err)
	}
	warnOfPowerfulBot(startCtx, log, fb)
	log.Info("per-run forge credentials enabled", "bot", fb.Bot, "forgejo_version", version)
	return fb, fb, nil
}

func warnOfPowerfulBot(ctx context.Context, log *slog.Logger, fb *forgebroker.Forgejo) {
	admin, err := fb.BotIsSiteAdmin(ctx)
	if err != nil {
		log.Warn("could not check whether the Forgejo bot is a site administrator", "bot", fb.Bot, "err", err)
		return
	}
	if admin {
		log.Warn("the Forgejo bot is a site administrator, and ploegd holds its password: "+
			"make it an ordinary user with write access to only the repositories Ploeg serves (threat model F-35)", "bot", fb.Bot)
	}
}
