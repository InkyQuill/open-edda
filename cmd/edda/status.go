package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"syscall"
	"time"

	"github.com/InkyQuill/open-edda/fileproject"
	"github.com/InkyQuill/open-edda/project"
)

type statusOptions struct {
	Offline, Online, JSON, Verbose, ReadOnly bool
	Timeout                                  time.Duration
}
type pathChange struct {
	Path   string `json:"path"`
	Change string `json:"change"`
}
type changeSummary struct {
	Added    int          `json:"added"`
	Modified int          `json:"modified"`
	Deleted  int          `json:"deleted"`
	Paths    []pathChange `json:"paths"`
}

func (s changeSummary) total() int { return s.Added + s.Modified + s.Deleted }
func changesBetween(base, current []project.TreeEntry) changeSummary {
	old, next := entryMap(base), entryMap(current)
	summary := changeSummary{Paths: []pathChange{}}
	for name, entry := range next {
		before, exists := old[name]
		if !exists {
			summary.Added++
			summary.Paths = append(summary.Paths, pathChange{name, "added"})
		} else if !equalEntry(before, entry) {
			summary.Modified++
			summary.Paths = append(summary.Paths, pathChange{name, "modified"})
		}
	}
	for name := range old {
		if _, exists := next[name]; !exists {
			summary.Deleted++
			summary.Paths = append(summary.Paths, pathChange{name, "deleted"})
		}
	}
	sort.Slice(summary.Paths, func(i, j int) bool { return summary.Paths[i].Path < summary.Paths[j].Path })
	return summary
}

type remoteStatus struct {
	State        string         `json:"state"`
	Version      string         `json:"version,omitempty"`
	CheckedAt    *time.Time     `json:"checked_at,omitempty"`
	Advanced     bool           `json:"advanced"`
	Changes      *changeSummary `json:"changes,omitempty"`
	Message      string         `json:"message,omitempty"`
	MatchesLocal *bool          `json:"matches_local,omitempty"`
}
type projectStatus struct {
	Schema        int                           `json:"schema_version"`
	Folder        string                        `json:"folder"`
	Server        string                        `json:"server"`
	Project       string                        `json:"project"`
	Base          string                        `json:"base_version"`
	Local         changeSummary                 `json:"local"`
	Remote        remoteStatus                  `json:"remote"`
	Conflicts     []string                      `json:"conflicts"`
	Excluded      []fileproject.InventoryNotice `json:"excluded"`
	Problems      []fileproject.InventoryNotice `json:"problems"`
	PendingSend   bool                          `json:"pending_send"`
	PendingUpdate bool                          `json:"pending_update"`
	PendingMove   bool                          `json:"pending_move"`
	Next          string                        `json:"next_action"`
}

func runNetworkStatus(root string, output io.Writer, options statusOptions) error {
	state, err := readCheckout(root)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, output, finish := observeSync(ctx, output, options.JSON)
	defer finish()
	scan := fileproject.ScanInventory
	if options.ReadOnly {
		scan = fileproject.ScanInventoryReadOnly
	}
	inventory, err := scan(ctx, root, state.localExclusions(), state.Base.Entries, state.Identity)
	if err != nil {
		return err
	}
	result := projectStatus{Schema: 1, Folder: inventory.Root, Server: state.Server, Project: state.Base.ProjectID, Base: state.Base.ID,
		Local: changesBetween(state.Base.Entries, inventory.Entries), Remote: remoteStatus{State: "offline"}, Conflicts: []string{}, Excluded: inventory.Excluded, Problems: inventory.Problems,
		PendingSend: state.Pending != nil, PendingUpdate: state.Update != "", PendingMove: state.Move != nil}
	var checkErr error
	if !options.Offline {
		syncPhase(ctx, "Checking server for changes")
		remote, err := checkRemoteStatus(ctx, state, options.Timeout)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			checkErr = err
			result.Remote.State, result.Remote.Message = remoteStatusFailure(err)
		} else {
			now := time.Now().UTC()
			changes := changesBetween(state.Base.Entries, remote.Entries)
			result.Remote = remoteStatus{State: "checked", Version: remote.ID, CheckedAt: &now, Advanced: remote.ID != state.Base.ID, Changes: &changes}
			if len(inventory.Problems) == 0 {
				matches := sameFiles(inventory.Entries, remote.Entries)
				result.Remote.MatchesLocal = &matches
			}
			if result.Remote.Advanced && len(inventory.Problems) == 0 {
				local := inventory
				local.Entries = localIdentities(state, inventory.Entries)
				_, conflicts, err := mergeSelection(updatePlan{Before: state, Remote: remote, Local: local, Choices: map[string]string{}})
				if err != nil {
					return err
				}
				if conflicts != nil {
					result.Conflicts = conflicts
				}
			}
		}
	}
	result.Next = statusNext(result)
	// End the transient display before printing results or diagnostics.
	finish()
	if options.JSON {
		if err := json.NewEncoder(output).Encode(result); err != nil {
			return err
		}
	} else {
		printProjectStatus(output, result, options.Verbose)
	}
	if checkErr != nil && !options.Online {
		fmt.Fprintf(diagnostics(output), "Warning: %s Server changes are unknown.\n", result.Remote.Message)
	}
	if len(result.Problems) > 0 {
		return errors.New("some local paths cannot be synchronized; inspect edda status --verbose and update .eddaignore")
	}
	if checkErr != nil && options.Online {
		return errors.New(result.Remote.Message)
	}
	return nil
}
func checkRemoteStatus(ctx context.Context, state checkout, timeout time.Duration) (project.ProjectVersion, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	connection, err := resolveConnection(state.Server)
	if err != nil {
		return project.ProjectVersion{}, err
	}
	client, err := newImportClient(connection.Server, state.Base.ProjectID, connection.Token)
	if err != nil {
		return project.ProjectVersion{}, err
	}
	remote, err := client.version(ctx, "versions/current")
	if err != nil {
		return remote, err
	}
	if err := validateCheckoutTree(remote.Entries); err != nil {
		return remote, fmt.Errorf("invalid server manifest: %w", err)
	}
	return remote, nil
}
func remoteStatusFailure(err error) (string, string) {
	if errors.Is(err, context.DeadlineExceeded) {
		return "unavailable", "Server check timed out. Try edda status again, or use --offline."
	}
	var status *importHTTPError
	if errors.As(err, &status) {
		switch status.code {
		case http.StatusUnauthorized:
			return "authentication_required", "Sign-in expired or was rejected. Run edda login."
		case http.StatusForbidden, http.StatusNotFound:
			return "inaccessible", "This project is unavailable to your account. Check your login and project access."
		}
	}
	return "unavailable", "Could not check the server. Check your connection and edda login, then retry."
}
func statusNext(s projectStatus) string {
	switch {
	case s.PendingMove:
		return "Run edda move to recover the unfinished move."
	case s.PendingUpdate:
		return "Run edda take to continue or recover the prepared update."
	case s.PendingSend:
		return "Run edda send to check the pending upload receipt."
	case len(s.Problems) > 0:
		return "Run edda status --verbose to inspect unsupported paths."
	case s.Remote.State == "authentication_required":
		return "Run edda login, then edda status."
	case s.Remote.State == "inaccessible":
		return "Check your project access, then run edda status."
	case s.Remote.State == "unavailable":
		return "Check your connection, then run edda status."
	case s.Remote.Advanced && s.Remote.MatchesLocal != nil && *s.Remote.MatchesLocal:
		return "Your files match the server. Run edda take to finish syncing this version."
	case s.Remote.Advanced && len(s.Conflicts) > 0:
		return "Run edda take; overlapping changes will need your choice."
	case s.Remote.Advanced:
		return "Run edda take to receive the server version."
	case s.Local.total() > 0:
		return "Run edda send to upload your changes."
	case s.Remote.State != "checked":
		return "Run edda status when connected to check for server changes."
	default:
		return "Everything is up to date."
	}
}
func changeText(s changeSummary) string {
	return fmt.Sprintf("%d changes (%d added, %d edited, %d removed)", s.total(), s.Added, s.Modified, s.Deleted)
}
func printProjectStatus(output io.Writer, s projectStatus, verbose bool) {
	heading(output, "Project status · "+terminalText(filepath.Base(s.Folder)))
	fmt.Fprintln(output)
	local := "No local changes"
	if s.Local.total() > 0 {
		local = fmt.Sprintf("Local changes: %d", s.Local.total())
		if verbose {
			local = "Local changes: " + changeText(s.Local)
		}
	}
	if s.Remote.Advanced && s.Remote.MatchesLocal != nil && *s.Remote.MatchesLocal {
		local = "Files already match the server"
	}
	statusLine(output, "On this device", local)
	switch s.Remote.State {
	case "checked":
		remote := "Up to date"
		if s.Remote.Advanced {
			remote = fmt.Sprintf("%d incoming changes", s.Remote.Changes.total())
			if verbose {
				remote = changeText(*s.Remote.Changes)
			}
			if s.Remote.Changes.total() == 0 {
				remote = "New saved version; no incoming file changes"
			}
		}
		color := "32"
		if s.Remote.Advanced {
			color = "33"
		}
		statusLine(output, "On the server", styled(output, color, remote))
	case "offline":
		statusLine(output, "On the server", "Not checked (--offline)")
	default:
		statusLine(output, "On the server", styled(output, "33", "Unknown — server check failed"))
	}
	if len(s.Conflicts) > 0 {
		statusLine(output, "Needs a choice", fmt.Sprintf("%d overlapping changes", len(s.Conflicts)))
	}
	if s.PendingMove {
		statusLine(output, "Unfinished", "A local move needs recovery")
	}
	if s.PendingUpdate {
		statusLine(output, "Unfinished", "An update needs resolution or recovery")
	}
	if s.PendingSend {
		statusLine(output, "Unfinished", "An upload needs confirmation")
	}
	if len(s.Problems) > 0 {
		statusLine(output, "Attention", fmt.Sprintf("%d unsupported paths", len(s.Problems)))
	}
	fmt.Fprintln(output)
	fmt.Fprintln(output, styled(output, "1", s.Next))
	if !verbose {
		fmt.Fprintln(output, styled(output, "2", "Details: edda status --verbose"))
		return
	}
	fmt.Fprintln(output)
	heading(output, "Connection")
	statusLine(output, "Server", styled(output, "36", terminalText(s.Server)))
	statusLine(output, "Project", styled(output, "36", terminalText(s.Project)))
	statusLine(output, "Base version", styled(output, "36", terminalText(s.Base)))
	if s.Remote.CheckedAt != nil {
		statusLine(output, "Checked", s.Remote.CheckedAt.Local().Format(time.RFC3339))
	}
	if s.Remote.Version != "" {
		statusLine(output, "Server version", styled(output, "36", terminalText(s.Remote.Version)))
	}
	printStatusPaths(output, "Local changes", s.Local.Paths)
	if s.Remote.Changes != nil {
		printStatusPaths(output, "Server changes", s.Remote.Changes.Paths)
	}
	if len(s.Excluded) > 0 {
		fmt.Fprintln(output)
		heading(output, "Excluded from sync")
		for _, e := range s.Excluded {
			fmt.Fprintf(output, "  %q — %s\n", e.Path, terminalText(e.Reason))
		}
	}
	if len(s.Problems) > 0 {
		fmt.Fprintln(output)
		heading(output, "Paths needing attention")
		for _, e := range s.Problems {
			fmt.Fprintf(output, "  %q — %s\n", e.Path, terminalText(e.Reason))
		}
	}
}
func printStatusPaths(output io.Writer, title string, paths []pathChange) {
	if len(paths) == 0 {
		return
	}
	fmt.Fprintln(output)
	heading(output, title)
	for _, change := range paths {
		fmt.Fprintf(output, "  %-9s %q\n", change.Change, change.Path)
	}
}
