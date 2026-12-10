package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/InkyQuill/open-edda/project"
)

const historyTextLimit = 1 << 20

var historyID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)

type historyFile struct {
	ID             string             `json:"id"`
	From           *project.TreeEntry `json:"from"`
	To             *project.TreeEntry `json:"to"`
	Status         string             `json:"status"`
	ContentChanged bool               `json:"content_changed"`
}

type historyDiff struct {
	SchemaVersion int    `json:"schema_version"`
	Project       string `json:"project"`
	From          string `json:"from_version"`
	To            string `json:"to_version"`
}

type historyContent struct {
	Kind string  `json:"kind"`
	Text *string `json:"text,omitempty"`
}

func runNetworkDiff(args []string, output io.Writer) error {
	root, rest := splitOptionalPath(args)
	flags := flag.NewFlagSet("diff", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	fromID := flags.String("from", "", "source version ID")
	toID := flags.String("to", "", "target version ID")
	entry := flags.String("entry", "", "file entry ID")
	machine := flags.Bool("json", false, "output JSON")
	allowUnavailable := flags.Bool("allow-unavailable", false, "report missing entry content per side")
	if err := flags.Parse(rest); err != nil {
		return err
	}
	if flags.NArg() != 0 || !*machine || !historyID.MatchString(*fromID) ||
		!historyID.MatchString(*toID) || *fromID == *toID || (*entry != "" && !project.ValidTreeID(*entry)) || (*allowUnavailable && *entry == "") {
		return errors.New("usage: edda diff CHECKOUT --from VERSION --to VERSION [--entry ID [--allow-unavailable]] --json")
	}
	state, err := readCheckout(root)
	if err != nil {
		return err
	}
	connection, err := resolveConnection(state.Server)
	if err != nil {
		return err
	}
	client, err := newImportClient(connection.Server, state.Base.ProjectID, connection.Token)
	if err != nil {
		return err
	}
	ctx := context.Background()
	from, err := readHistoryManifest(ctx, client, *fromID)
	if err != nil {
		return err
	}
	to, err := readHistoryManifest(ctx, client, *toID)
	if err != nil {
		return err
	}

	header := historyDiff{SchemaVersion: 1, Project: state.Base.ProjectID, From: from.ID, To: to.ID}
	files := historyFiles(from.Entries, to.Entries)
	if *entry == "" {
		return json.NewEncoder(output).Encode(struct {
			historyDiff
			Files []historyFile `json:"files"`
		}{header, files})
	}
	for _, file := range files {
		if file.ID != *entry {
			continue
		}
		old, err := readHistoryContent(ctx, client, from.ID, file.From, *allowUnavailable)
		if err != nil {
			return err
		}
		newer, err := readHistoryContent(ctx, client, to.ID, file.To, *allowUnavailable)
		if err != nil {
			return err
		}
		return json.NewEncoder(output).Encode(struct {
			historyDiff
			File        historyFile     `json:"file"`
			FromContent *historyContent `json:"from_content"`
			ToContent   *historyContent `json:"to_content"`
		}{header, file, old, newer})
	}
	return errors.New("entry is not a file in either selected version")
}

func readHistoryManifest(ctx context.Context, client *importClient, id string) (project.ProjectVersion, error) {
	var version project.ProjectVersion
	response, err := client.request(ctx, "GET", "versions/"+url.PathEscape(id), nil, 0)
	if err != nil {
		return version, err
	}
	defer response.Body.Close()
	const limit = 8 << 20
	data, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil || len(data) > limit || !utf8.Valid(data) || json.Unmarshal(data, &version) != nil ||
		version.ID != id || version.ProjectID != client.projectID || project.ValidateTree(version.Entries) != nil {
		return version, errors.New("invalid historical manifest")
	}
	return version, nil
}

func historyFiles(from, to []project.TreeEntry) []historyFile {
	byID := make(map[string]historyFile, len(from)+len(to))
	for _, e := range from {
		if e.Kind == "file" {
			byID[e.ID] = historyFile{ID: e.ID, From: &e, Status: "deleted", ContentChanged: true}
		}
	}
	for _, e := range to {
		if e.Kind != "file" {
			continue
		}
		f, present := byID[e.ID]
		if !present {
			byID[e.ID] = historyFile{ID: e.ID, To: &e, Status: "added", ContentChanged: true}
			continue
		}
		f.To = &e
		f.ContentChanged = f.From.SHA256 != e.SHA256
		switch {
		case f.From.Path != e.Path:
			f.Status = "renamed"
		case f.ContentChanged:
			f.Status = "modified"
		default:
			f.Status = "unchanged"
		}
		byID[e.ID] = f
	}
	files := make([]historyFile, 0, len(byID))
	for _, file := range byID {
		files = append(files, file)
	}
	slices.SortFunc(files, func(a, b historyFile) int {
		displayPath := func(f historyFile) string {
			if f.To != nil {
				return f.To.Path
			}
			return f.From.Path
		}
		if byPath := strings.Compare(displayPath(a), displayPath(b)); byPath != 0 {
			return byPath
		}
		return strings.Compare(a.ID, b.ID)
	})
	return files
}

func readHistoryContent(ctx context.Context, client *importClient, version string, entry *project.TreeEntry, allowUnavailable bool) (*historyContent, error) {
	if entry == nil {
		return nil, nil
	}
	if entry.Bytes > historyTextLimit {
		return &historyContent{Kind: "too_large"}, nil
	}
	response, err := client.request(ctx, "GET", "versions/"+url.PathEscape(version)+"/entries/"+url.PathEscape(entry.ID), nil, 0)
	if err != nil {
		var status *importHTTPError
		if allowUnavailable && errors.As(err, &status) && status.code == http.StatusNotFound {
			return &historyContent{Kind: "unavailable"}, nil
		}
		return nil, err
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, entry.Bytes+1))
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(data)
	if int64(len(data)) != entry.Bytes || hex.EncodeToString(sum[:]) != entry.SHA256 {
		return nil, errors.New("historical file failed integrity check")
	}
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return &historyContent{Kind: "binary"}, nil
	}
	value := string(data)
	return &historyContent{Kind: "text", Text: &value}, nil
}
