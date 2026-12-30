package server

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/casapps/casai/src/server/database"
)

var maintenanceSecurityID = regexp.MustCompile(`^sec_[a-f0-9]{16}$`)
var maintenanceSecurityCVE = regexp.MustCompile(`^CVE-[0-9]{4}-[0-9]{4,}$`)

type maintenanceSecurityCommand struct {
	Action, TrackingID, Status, Comment, DisclosureDate, Severity, CVE, Output string
	HasStatus, HasComment, HasDisclosureDate, HasSeverity, HasCVE              bool
	Startup                                                                    []string
}

type maintenanceSecurityReport struct {
	TrackingID        string
	Severity          string
	Component         string
	Status            string
	ResearcherComment string
	DisclosureDate    string
	CreatedAt         string
	UpdatedAt         string
	CVEID             string
}

type securityStatusNotice func(context.Context, string, string, string) (bool, error)

type securityMaintenanceRuntime struct {
	Store            *database.Store
	Guard            *maintenancePGPGuard
	Output           io.Writer
	SendStatusNotice securityStatusNotice
}

func isSecurityMaintenanceCommand(args []string) bool {
	seen := false
	for index := 0; index < len(args); index++ {
		argument := args[index]
		if argument == "--maintenance" {
			seen = true
			continue
		}
		if !seen || strings.HasPrefix(argument, "-") {
			if seen && maintenanceFlagHasValue(argument) && index+1 < len(args) {
				index++
			}
			continue
		}
		return argument == "security"
	}
	return false
}

func parseMaintenanceSecurityCommand(args []string) (maintenanceSecurityCommand, error) {
	command := maintenanceSecurityCommand{Action: "help", Output: ""}
	seenMaintenance, seenSecurity := false, false
	positionals := []string{}
	for index := 0; index < len(args); index++ {
		argument := args[index]
		if argument == "--maintenance" {
			if seenMaintenance {
				return command, errors.New("multiple maintenance commands supplied")
			}
			seenMaintenance = true
			continue
		}
		if !seenMaintenance {
			command.Startup = append(command.Startup, argument)
			continue
		}
		if !seenSecurity {
			if strings.HasPrefix(argument, "-") {
				command.Startup = append(command.Startup, argument)
				if maintenanceFlagHasValue(argument) && index+1 < len(args) {
					index++
					command.Startup = append(command.Startup, args[index])
				}
				continue
			}
			if argument != "security" {
				return command, errors.New("maintenance security command is required")
			}
			seenSecurity = true
			continue
		}
		if command.Action == "help" {
			if argument == "--help" || argument == "-h" {
				return command, nil
			}
			if argument != "list" && argument != "show" && argument != "export" && argument != "update" {
				return command, errors.New("unsupported security maintenance action")
			}
			command.Action = argument
			continue
		}
		if strings.HasPrefix(argument, "--") {
			var target *string
			switch argument {
			case "--status":
				target = &command.Status
				command.HasStatus = true
			case "--comment":
				target = &command.Comment
				command.HasComment = true
			case "--disclosure-date":
				target = &command.DisclosureDate
				command.HasDisclosureDate = true
			case "--severity":
				target = &command.Severity
				command.HasSeverity = true
			case "--cve":
				target = &command.CVE
				command.HasCVE = true
			case "--output":
				target = &command.Output
			default:
				return command, fmt.Errorf("unknown security maintenance option %q", argument)
			}
			if index+1 >= len(args) || strings.HasPrefix(args[index+1], "--") {
				return command, fmt.Errorf("%s requires a value", argument)
			}
			index++
			*target = args[index]
			continue
		}
		positionals = append(positionals, argument)
	}
	if !seenMaintenance {
		return command, errors.New("--maintenance is required")
	}
	if !seenSecurity || command.Action == "help" {
		return command, nil
	}
	switch command.Action {
	case "list":
		if len(positionals) != 0 || command.HasComment || command.HasDisclosureDate || command.HasSeverity || command.HasCVE || command.Output != "" {
			return command, errors.New("security list accepts only --status")
		}
		if command.HasStatus && !validSecurityStatus(command.Status) {
			return command, errors.New("security status is invalid")
		}
	case "show", "export":
		if len(positionals) != 1 || !maintenanceSecurityID.MatchString(positionals[0]) {
			return command, errors.New("security action requires one valid tracking id")
		}
		command.TrackingID = positionals[0]
		if command.Action == "show" && (command.HasStatus || command.HasComment || command.HasDisclosureDate || command.HasSeverity || command.HasCVE || command.Output != "") {
			return command, errors.New("security show accepts no options")
		}
		if command.Action == "export" && (command.HasStatus || command.HasComment || command.HasDisclosureDate || command.HasSeverity || command.HasCVE) {
			return command, errors.New("security export accepts only --output")
		}
	case "update":
		if len(positionals) != 1 || !maintenanceSecurityID.MatchString(positionals[0]) {
			return command, errors.New("security update requires one valid tracking id")
		}
		command.TrackingID = positionals[0]
		if !command.HasStatus && !command.HasComment && !command.HasDisclosureDate && !command.HasSeverity && !command.HasCVE {
			return command, errors.New("security update requires at least one field")
		}
		if command.HasStatus && !validSecurityStatus(command.Status) {
			return command, errors.New("security status is invalid")
		}
		if command.HasSeverity && !validSecuritySeverity(command.Severity) {
			return command, errors.New("security severity is invalid")
		}
		if command.HasCVE && command.CVE != "" && !maintenanceSecurityCVE.MatchString(command.CVE) {
			return command, errors.New("security CVE id is invalid")
		}
		if command.HasComment && (len([]rune(command.Comment)) > 2000 || strings.ContainsRune(command.Comment, 0)) {
			return command, errors.New("security comment exceeds 2000 characters or contains a null byte")
		}
		if command.HasDisclosureDate && command.DisclosureDate != "" {
			if _, err := time.Parse("2006-01-02", command.DisclosureDate); err != nil {
				return command, errors.New("disclosure date must use YYYY-MM-DD")
			}
		}
	}
	return command, nil
}

func validSecurityStatus(status string) bool {
	return containsSecurity([]string{"received", "triaged", "confirmed", "patching", "disclosed", "wont_fix"}, status)
}
func validSecuritySeverity(severity string) bool {
	return containsSecurity([]string{"critical", "high", "medium", "low", "informational"}, severity)
}
func containsSecurity(values []string, value string) bool {
	for _, candidate := range values {
		if candidate == value {
			return true
		}
	}
	return false
}

func (runtime *securityMaintenanceRuntime) Run(ctx context.Context, args []string) error {
	command, err := parseMaintenanceSecurityCommand(args)
	if err != nil {
		return commandError{code: 2, err: err}
	}
	output := io.Writer(os.Stdout)
	if runtime != nil && runtime.Output != nil {
		output = runtime.Output
	}
	if command.Action == "help" {
		_, err := fmt.Fprintln(output, "Security report maintenance commands:\n  security list [--status STATUS]\n  security show TRACKING_ID\n  security export TRACKING_ID [--output FILE]\n  security update TRACKING_ID [--status STATUS] [--comment TEXT] [--disclosure-date YYYY-MM-DD] [--severity LEVEL] [--cve CVE-ID]")
		return err
	}
	if ctx == nil || runtime == nil || runtime.Store == nil || runtime.Guard == nil {
		return errors.New("security maintenance runtime is incomplete")
	}
	actor, err := runtime.Guard.Authorize(ctx, "security.report_"+command.Action)
	if err != nil {
		return err
	}
	switch command.Action {
	case "list":
		return runtime.list(ctx, output, command.Status, command.HasStatus)
	case "show":
		return runtime.show(ctx, output, command.TrackingID)
	case "export":
		return runtime.export(ctx, output, command.TrackingID, command.Output, actor)
	case "update":
		return runtime.update(ctx, output, command, actor)
	default:
		return commandError{code: 2, err: errors.New("unsupported security maintenance action")}
	}
}

func (runtime *securityMaintenanceRuntime) list(ctx context.Context, output io.Writer, status string, filter bool) error {
	if !filter {
		status = ""
	}
	reports, err := runtime.Store.ListSecurityReports(ctx, status)
	if err != nil {
		return err
	}
	for _, report := range reports {
		if _, err := fmt.Fprintf(output, "%s\t%s\t%s\t%s\t%s\t%s\n", report.TrackingID, report.Status, report.Severity, report.Component, report.CreatedAt, report.UpdatedAt); err != nil {
			return err
		}
	}
	return nil
}

func (runtime *securityMaintenanceRuntime) readReport(ctx context.Context, id string) (maintenanceSecurityReport, error) {
	metadata, err := runtime.Store.GetSecurityReportMetadata(ctx, id)
	if err != nil {
		return maintenanceSecurityReport{}, err
	}
	return maintenanceSecurityReport{TrackingID: metadata.TrackingID, Severity: metadata.Severity, Component: metadata.Component, Status: metadata.Status, ResearcherComment: metadata.ResearcherComment, DisclosureDate: nullableSecurityString(metadata.DisclosureDate), CreatedAt: metadata.CreatedAt, UpdatedAt: metadata.UpdatedAt, CVEID: nullableSecurityString(metadata.CVEID)}, nil
}

func (runtime *securityMaintenanceRuntime) show(ctx context.Context, output io.Writer, id string) error {
	report, err := runtime.readReport(ctx, id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("security report was not found")
		}
		return err
	}
	_, err = fmt.Fprintf(output, "tracking_id: %s\nstatus: %s\nseverity: %s\ncomponent: %s\ncreated_at: %s\nupdated_at: %s\nresearcher_comment: %s\ndisclosure_date: %s\ncve_id: %s\n", report.TrackingID, report.Status, report.Severity, report.Component, report.CreatedAt, report.UpdatedAt, maintenanceSecurityOutput(report.ResearcherComment), report.DisclosureDate, report.CVEID)
	return err
}

func maintenanceSecurityOutput(value string) string {
	return strings.Map(func(character rune) rune {
		if character < 0x20 || character == 0x7f {
			return ' '
		}
		return character
	}, value)
}

func nullableSecurityString(value sql.NullString) string {
	if value.Valid {
		return value.String
	}
	return ""
}

func (runtime *securityMaintenanceRuntime) export(ctx context.Context, output io.Writer, id, destination string, actor PGPActionActor) error {
	ciphertext, _, err := runtime.Store.ExportSecurityReportCiphertext(ctx, id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("security report was not found")
		}
		return err
	}
	if destination == "-" {
		if _, err := output.Write(ciphertext); err != nil {
			return err
		}
	} else {
		if destination == "" {
			destination = id + ".asc"
		}
		file, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return err
		}
		_, writeErr := file.Write(ciphertext)
		closeErr := file.Close()
		if writeErr != nil {
			_ = os.Remove(destination)
			return writeErr
		}
		if closeErr != nil {
			_ = os.Remove(destination)
			return closeErr
		}
	}
	return runtime.Store.RecordSecurityReportExported(ctx, id, actor.Type, actor.ID)
}

func (runtime *securityMaintenanceRuntime) update(ctx context.Context, output io.Writer, command maintenanceSecurityCommand, actor PGPActionActor) error {
	update := database.SecurityReportUpdate{ActorType: actor.Type, ActorID: actor.ID}
	if command.HasStatus {
		update.Status = &command.Status
	}
	if command.HasSeverity {
		update.Severity = &command.Severity
	}
	if command.HasComment {
		update.ResearcherComment = &command.Comment
	}
	if command.HasDisclosureDate {
		update.DisclosureDate = &command.DisclosureDate
	}
	if command.HasCVE {
		update.CVEID = &command.CVE
	}
	result, err := runtime.Store.UpdateSecurityReport(ctx, command.TrackingID, update)
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New("security report was not found")
	}
	if err != nil {
		return err
	}
	if runtime.SendStatusNotice != nil && result.Changed {
		if _, err := runtime.SendStatusNotice(ctx, command.TrackingID, result.Status, result.CVEID); err != nil {
			return err
		}
	}
	_, err = fmt.Fprintf(output, "updated %s\n", command.TrackingID)
	return err
}
