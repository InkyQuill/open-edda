package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"

	"github.com/InkyQuill/open-edda/fileproject"
)

func runNetworkTake(args []string, output io.Writer) error {
	flags := flag.NewFlagSet("take", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	root, rest := splitOptionalPath(args)
	quiet := flags.Bool("quiet", false, "hide progress")
	prepareOnly := flags.Bool("prepare-only", false, "prepare review snapshots without applying")
	jsonOutput := flags.Bool("json", false, "machine-readable output")
	restart := flags.Bool("restart", false, "archive an un-applied plan and inspect the current files again")
	if err := flags.Parse(rest); err != nil {
		return err
	}
	if *jsonOutput && !*prepareOnly {
		return errors.New("--json requires --prepare-only")
	}
	if *prepareOnly && *restart {
		return errors.New("--prepare-only cannot restart a plan")
	}
	if flags.NArg() != 0 {
		return errors.New("take accepts one checkout path")
	}
	root, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	if _, err = readCheckout(root); err != nil {
		return err
	}
	unlock, err := lockCheckout(root)
	if err != nil {
		return err
	}
	defer unlock()
	state, err := readCheckout(root)
	if err != nil {
		return err
	}
	if state.Move != nil {
		return errors.New("unfinished move; run edda move CHECKOUT to recover")
	}
	if *prepareOnly && state.Pending != nil {
		return errors.New("pending send must be reconciled before preparing review")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, output, finishProgress := observeSync(ctx, output, *quiet)
	defer finishProgress()
	syncPhase(ctx, "Checking remote manifest")

	if state.Update != "" {
		p, err := loadUpdate(root, state)
		if err != nil {
			return err
		}
		if *prepareOnly {
			if p.Phase == "ready" {
				live, scanErr := localSnapshot(ctx, root, "", "*")
				if scanErr != nil {
					return errors.New("cannot verify working tree")
				}
				if !p.ReviewOnly || !reflect.DeepEqual(live, p.Snapshot) {
					state, p, err = refreshReview(ctx, root, state, p)
					if err != nil {
						return err
					}
				}
			}
			return writeReview(root, state, p, output)
		}
		switch p.Phase {
		case "applying", "committed", "rolled-back":
			if err := recoverUpdate(root, state, p); err != nil {
				return err
			}
			fmt.Fprintf(output, "Recovered interrupted update. Snapshots and displaced edits: %s\n", filepath.Join(root, ".edda", state.Update))
			return nil
		case "ready":
			if !*restart {
				return finishTake(ctx, root, state, p, output)
			}
			state.Update = ""
			if err = writePrivateJSON(checkoutPath(root), state); err != nil {
				return err
			}
		default:
			return errors.New("unknown update phase")
		}
	}
	c, err := resolveConnection(state.Server)
	if err != nil {
		return err
	}
	client, err := newImportClient(c.Server, state.Base.ProjectID, c.Token)
	if err != nil {
		return err
	}
	if state.Pending != nil {
		receipt, receiptErr := client.version(ctx, "operations/"+state.Pending.Operation)
		if receiptErr == nil {
			ackOutput := output
			if *prepareOnly {
				ackOutput = io.Discard
			}
			if err = acknowledgeSend(root, state, receipt, ackOutput); err != nil {
				return err
			}
			state, err = readCheckout(root)
			if err != nil {
				return err
			}
		} else {
			var status *importHTTPError
			if !errors.As(receiptErr, &status) || status.code != http.StatusNotFound {
				return receiptErr
			}
		}
	}
	remote, err := client.version(ctx, "versions/current")
	if err != nil {
		return err
	}
	if remote.ID == state.Base.ID {
		if state.Pending != nil {
			return errors.New("send is still unacknowledged; retry send before taking updates")
		}
		if *prepareOnly {
			return writeNoReview(output)
		}
		fmt.Fprintln(output, "Already at the remote version. Local edits are unchanged.")
		return nil
	}
	if err = validateRemoteSelection(state, remote.Entries); err != nil {
		return err
	}
	incoming := map[string]bool{}
	known := entryMap(state.Base.Entries)
	for _, entry := range remote.Entries {
		if _, ok := known[entry.Path]; !ok {
			incoming[entry.Path] = entry.Kind == "directory"
		}
	}
	for _, entry := range remote.Entries {
		for _, name := range state.Untracked {
			if entry.Path == name || strings.HasPrefix(entry.Path, name+"/") {
				if before, ok := known[entry.Path]; !ok || before != entry {
					return fmt.Errorf("remote changed locally untracked path %q; use edda rm --undo %q, take and reconcile before removing it again", entry.Path, name)
				}
			}
		}
	}
	ignored, err := fileproject.IgnoredPaths(root, incoming)
	if err != nil {
		return err
	}
	if len(ignored) > 0 {
		return fmt.Errorf("remote paths overlap local ignore rules: %q; adjust .eddaignore before taking updates", ignored)
	}
	inventory, err := fileproject.ScanInventory(ctx, root, state.localExclusions(), state.Base.Entries, state.Identity)
	if err != nil {
		return err
	}
	if len(inventory.Problems) > 0 {
		reportInventoryProblems(inventory, output)
		return errors.New("exclude these paths in .eddaignore before updating")
	}
	directory, err := os.MkdirTemp(filepath.Join(root, ".edda"), "update-")
	if err != nil {
		return err
	}
	recorded := false
	defer func() {
		if !recorded {
			os.RemoveAll(directory)
		}
	}()
	for _, name := range []string{"local", "remote", "base"} {
		if err = os.Mkdir(filepath.Join(directory, name), 0700); err != nil {
			return err
		}
	}
	snapshot, err := localSnapshotPhase(ctx, root, "", "Inspecting local working tree")
	if err != nil {
		return err
	}
	p := updatePlan{Incremental: true, Before: state, Remote: remote, Local: inventory, Snapshot: snapshot, Choices: map[string]string{}, Phase: "ready"}
	p.Local.Entries = localIdentities(state, inventory.Entries)
	_, p.Conflicts, err = mergeSelection(p)
	if *prepareOnly {
		p.ReviewOnly = true
		structural := len(p.Conflicts) == 1 && p.Conflicts[0] == "."
		p.Conflicts = reviewPaths(p)
		if structural {
			p.Conflicts = append(p.Conflicts, ".")
		}
	}
	if err != nil {
		return err
	}
	if *prepareOnly && len(p.Conflicts) == 0 {
		return writeNoReview(output)
	}
	if err = prepareIncremental(ctx, client, root, directory, p); err != nil {
		return err
	}
	verify, err := fileproject.ScanInventory(ctx, root, state.localExclusions(), state.Base.Entries, state.Identity)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(inventory, verify) {
		return errors.New("local inventory changed while preparing; retry take")
	}

	state.Update = filepath.Base(directory)
	if err = saveUpdate(root, state, p); err != nil {
		return err
	}
	// Once publishing the reference is attempted, retain snapshots even if the
	// final directory sync fails after the reference rename succeeded.
	recorded = true
	if err = writePrivateJSON(checkoutPath(root), state); err != nil {
		return err
	}
	if *prepareOnly {
		return writeReview(root, state, p, output)
	}
	return finishTake(ctx, root, state, p, output)
}
func finishTake(ctx context.Context, root string, state checkout, p updatePlan, output io.Writer) error {
	if p.ReviewOnly {
		return errors.New("review update requires explicit structured resolution")
	}
	_, conflicts, err := mergeSelection(p)
	if err != nil {
		return err
	}
	if len(conflicts) > 0 {
		for _, name := range conflicts {
			if !conflictPathExists(p, name) {
				p.Conflicts = append(p.Conflicts, name)
			}
		}
		if err := saveUpdate(root, state, p); err != nil {
			return err
		}
		for _, name := range conflicts {
			fmt.Fprintf(output, "Conflict: %q\n", name)
		}
		fmt.Fprintf(output, "Base/local/remote snapshots: %s\n", filepath.Join(root, ".edda", state.Update))
		return errors.New("update requires choices; use edda resolve --path PATH --use local|remote, then edda take")
	}
	syncPhase(ctx, "Preparing update transaction")
	if err = applyUpdate(ctx, root, state, p); err != nil {
		return fmt.Errorf("update stopped; run take to recover or inspect status: %w", err)
	}
	heading(output, styled(output, "32", "Server changes received."))
	fmt.Fprintln(output, "Your local edits are preserved. Use edda status to review them.")
	fmt.Fprintf(output, "Backups: %s\n", filepath.Join(root, ".edda", state.Update))
	return nil
}
func runNetworkConflicts(root string, output io.Writer) error {
	state, err := readCheckout(root)
	if err != nil {
		return err
	}
	if state.Update == "" {
		fmt.Fprintln(output, "No prepared update conflicts.")
		return nil
	}
	p, err := loadUpdate(root, state)
	if err != nil {
		return err
	}
	fmt.Fprintf(output, "Update phase: %s\nSnapshots: %s\n", p.Phase, filepath.Join(root, ".edda", state.Update))
	_, conflicts, err := mergeSelection(p)
	if err != nil {
		return err
	}
	for _, name := range conflicts {
		fmt.Fprintf(output, "Conflict: %q\n", name)
	}
	return nil
}
func runNetworkResolve(args []string, output io.Writer) error {
	flags := flag.NewFlagSet("resolve", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	root, rest := splitOptionalPath(args)
	jsonOutput := flags.Bool("json", false, "machine-readable output")
	expected := flags.String("expected-revision", "", "review revision")
	choicesFile := flags.String("choices-json", "", "JSON choices file")
	apply := flags.Bool("apply", false, "apply reviewed choices")
	name := flags.String("path", "", "conflicting relative path, or . for the whole tree")
	side := flags.String("use", "", "local or remote")
	if err := flags.Parse(rest); err != nil {
		return err
	}
	if *jsonOutput || *expected != "" || *choicesFile != "" || *apply {
		if !*jsonOutput || *expected == "" || *choicesFile == "" || !*apply || *name != "" || *side != "" || flags.NArg() != 0 {
			return errors.New("invalid structured resolve arguments")
		}
		return resolveReview(root, *expected, *choicesFile, output)
	}
	if *name == "" && interactiveInput() {
		if err := runNetworkConflicts(root, output); err != nil {
			return err
		}
	}
	if err := askValue(name, "Conflict path (--path)", "", output); err != nil {
		return err
	}
	if err := askChoice(side, "Use version (--use)", []string{"local", "remote"}, output); err != nil {
		return err
	}
	if flags.NArg() != 0 || !safeConflictPath(*name) || *name == "" || (*side != "local" && *side != "remote") {
		return errors.New("usage: edda resolve CHECKOUT --path PATH --use local|remote")
	}
	if _, err := readCheckout(root); err != nil {
		return err
	}
	unlock, err := lockCheckout(root)
	if err != nil {
		return err
	}
	defer unlock()
	state, err := readCheckout(root)
	if err != nil {
		return err
	}
	p, err := loadUpdate(root, state)
	if err != nil {
		return err
	}
	if p.Phase != "ready" {
		return errors.New("run take to recover the interrupted application first")
	}
	if !conflictPathExists(p, *name) {
		return errors.New("path is not a recorded conflict")
	}
	if p.Choices == nil {
		p.Choices = map[string]string{}
	}
	p.Choices[*name] = *side
	if err = saveUpdate(root, state, p); err != nil {
		return err
	}
	fmt.Fprintln(output, "Choice recorded. Run take to apply after resolving all conflicts.")
	return nil
}
