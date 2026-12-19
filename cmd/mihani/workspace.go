package main

import (
	"github.com/SSNamahsos/Mihani-Code/internal/config"
	"github.com/SSNamahsos/Mihani-Code/internal/session"
)

// applyWorkspaceModel points cfg at the provider and model last used in dir, so
// opening a terminal in a folder resumes on the model that folder was using
// instead of the global default. It changes nothing when the folder has no
// history or the remembered model is no longer offered.
func applyWorkspaceModel(cfg *config.Config, dir string) bool {
	provider, model, ok := session.RecallModel(dir)
	if !ok {
		return false
	}
	return cfg.UseModel(provider, model)
}
