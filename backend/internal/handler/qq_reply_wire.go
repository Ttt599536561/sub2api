package handler

import (
	"database/sql"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/qqreply"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

func ProvideQQReplyTemplateHandler(db *sql.DB, settings *service.SettingService, cfg *config.Config) *QQReplyTemplateHandler {
	return &QQReplyTemplateHandler{store: qqreply.NewStore(db), settings: settings, cfg: cfg}
}
