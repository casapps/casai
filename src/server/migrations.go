package server

import (
	"context"
	"fmt"
	"regexp"

	"github.com/casapps/casai/src/server/database"
)

type migrationStep struct {
	version string
	apply   func(context.Context, *database.Store) error
}

var migrationSteps = []migrationStep{}

var migrationVersionPattern = regexp.MustCompile(`^[0-9]{12}$`)

func runMigrations(ctx context.Context, store *database.Store, recordedVersion string, steps []migrationStep) error {
	if len(steps) == 0 {
		return nil
	}
	if store == nil {
		return fmt.Errorf("database is required to apply specification migrations")
	}
	previousVersion := ""
	for _, step := range steps {
		if !migrationVersionPattern.MatchString(step.version) || previousVersion != "" && step.version <= previousVersion {
			return fmt.Errorf("migration versions must be twelve-digit timestamps in ascending order")
		}
		if step.apply == nil {
			return fmt.Errorf("migration %s has no apply function", step.version)
		}
		previousVersion = step.version
	}
	if recordedVersion != "" && !migrationVersionPattern.MatchString(recordedVersion) {
		return fmt.Errorf("recorded specification version must be a twelve-digit timestamp")
	}
	for _, step := range steps {
		if step.version <= recordedVersion {
			continue
		}
		if err := step.apply(ctx, store); err != nil {
			return fmt.Errorf("apply specification migration %s: %w", step.version, err)
		}
		if err := store.SetServerState(ctx, "spec_version", step.version); err != nil {
			return fmt.Errorf("record applied specification migration %s: %w", step.version, err)
		}
	}
	return nil
}
