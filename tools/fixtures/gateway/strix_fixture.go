package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/dbpprt/dieter/internal/model"
	"github.com/dbpprt/dieter/internal/security/vault"
	boardstore "github.com/dbpprt/dieter/internal/store"
	"github.com/dbpprt/dieter/internal/store/kanban"
	"github.com/dbpprt/dieter/internal/store/vaults"
)

// seedStrixFixture prepares a real Strix scan from the apps: a "Strix demo"
// project cloned from source (a Git repository of an app to scan) and the
// vault item "strix" Strix's turns read their model from. The item comes from
// STRIX_FIXTURE_API_KEY (its password), STRIX_FIXTURE_API_BASE (its URL) and
// STRIX_FIXTURE_NOTES (KEY=VALUE lines, e.g. STRIX_LLM=…), so the key never
// appears in flags or logs.
func seedStrixFixture(ctx context.Context, data *boardstore.Store, home, source, daemonID string) error {
	key := os.Getenv("STRIX_FIXTURE_API_KEY")
	if key == "" {
		return errors.New("-strix-fixture needs STRIX_FIXTURE_API_KEY")
	}
	repository := filepath.Join(home, "strix-demo")
	for _, command := range [][]string{
		{"git", "clone", "--quiet", source, repository},
		{"git", "-C", repository, "config", "user.name", "Dieter Isolated E2E"},
		{"git", "-C", repository, "config", "user.email", "dieter@localhost"},
	} {
		process := exec.CommandContext(ctx, command[0], command[1:]...)
		process.Env = isolatedGitEnvironment(os.Environ())
		if output, err := process.CombinedOutput(); err != nil {
			return fmt.Errorf("%s: %s: %w", strings.Join(command, " "), output, err)
		}
	}
	project, err := data.Kanban.CreateProject(kanban.CreateProjectInput{Name: "Strix demo", Path: repository, BaseBranch: "main"})
	if err != nil {
		return err
	}
	if _, err = data.Kanban.CreateBoard(kanban.CreateBoardInput{Project: project.ID, Name: "Security", Workflow: model.WorkflowReview}); err != nil {
		return err
	}
	store := vaults.New(data)
	if _, err = store.Init("Isolated E2E", daemonID); err != nil {
		return err
	}
	item := vault.Item{Name: "strix", Password: key, Notes: os.Getenv("STRIX_FIXTURE_NOTES")}
	if base := os.Getenv("STRIX_FIXTURE_API_BASE"); base != "" {
		item.URLs = []string{base}
	}
	_, err = store.CreateItem(item, "fixture")
	return err
}
