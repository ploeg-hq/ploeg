package worker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/contextbundle"
	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/knowledge"
	"github.com/ploeg-hq/ploeg/pkg/okf"
)

// Context bundles (proposed, proof of concept): files people attached to the
// Work Item, unpacked outside the clone so a writer cannot commit them.

// contextKnowledgeSource names the OKF concepts found inside context when
// they join the knowledge pack selection.
const contextKnowledgeSource = "context"

// maxIndexedPaths caps the file paths index.md lists per item.
const maxIndexedPaths = 50

// PrepareContext downloads every context item with the Run's capability,
// verifies its size and sha256 against the claim, and unpacks it under
// dir/NN-<slug>. It writes dir/index.md and returns the Run's provenance and
// the index. Any failure is returned: a Run never starts on context it could
// not verify.
func PrepareContext(ctx context.Context, api *APIClient, runToken string, refs []harness.ContextRef, dir string) ([]harness.ContextItem, string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, "", err
	}
	items := make([]harness.ContextItem, 0, len(refs))
	var sections []string
	for i, ref := range refs {
		label := fmt.Sprintf("context item %q (%s)", ref.Name, ref.ID)
		data, err := api.ContextBundle(ctx, runToken, ref)
		if err != nil {
			return nil, "", fmt.Errorf("%s could not be downloaded: %w", label, err)
		}
		if int64(len(data)) != ref.Bytes {
			return nil, "", fmt.Errorf("%s did not verify: ploegd sent %d bytes, the claim said %d", label, len(data), ref.Bytes)
		}
		sum := sha256.Sum256(data)
		if got := hex.EncodeToString(sum[:]); got != ref.SHA256 {
			return nil, "", fmt.Errorf("%s did not verify: its sha256 is %s, the claim said %s", label, got, ref.SHA256)
		}
		sub := fmt.Sprintf("%02d-%s", i+1, contextSlug(ref.Name))
		manifest, err := contextbundle.Unpack(ref.Name, data, filepath.Join(dir, sub), contextbundle.DefaultLimits())
		if err != nil {
			return nil, "", fmt.Errorf("%s could not be unpacked: %w", label, err)
		}
		items = append(items, harness.ContextItem{ID: ref.ID, Name: ref.Name, SHA256: ref.SHA256, Files: len(manifest.Files),
			Bytes: ref.Bytes, AddedAt: ref.AddedAt, Phase: ref.Phase, Note: ref.Note})
		sections = append(sections, contextIndexSection(dir, sub, ref, manifest))
	}
	index := fmt.Sprintf("# Context from people\n\n%d item(s), oldest first. Each directory holds one item as the person attached it.\n\n%s",
		len(refs), strings.Join(sections, "\n"))
	if err := os.WriteFile(filepath.Join(dir, okf.IndexFile), []byte(index), 0o644); err != nil {
		return nil, "", err
	}
	return items, index, nil
}

// contextIndexSection lists an item's files by their full path: an agent
// works in its clone and looks there for a relative one.
func contextIndexSection(dir, sub string, ref harness.ContextRef, m contextbundle.Manifest) string {
	var b strings.Builder
	fmt.Fprintf(&b, "## %s: %s\n\n", sub, ref.Name)
	if ref.Phase == "while_steering" {
		fmt.Fprintf(&b, "- Added %s **while steering**: newer than the Work Item description.\n", ref.AddedAt.UTC().Format(time.RFC3339))
	} else {
		fmt.Fprintf(&b, "- Added %s, before the work started.\n", ref.AddedAt.UTC().Format(time.RFC3339))
	}
	if ref.Note != "" {
		fmt.Fprintf(&b, "- Note: %s\n", strings.ReplaceAll(ref.Note, "\n", " "))
	}
	fmt.Fprintf(&b, "- %d file(s):\n", len(m.Files))
	for i, f := range m.Files {
		if i == maxIndexedPaths {
			fmt.Fprintf(&b, "  - ... and %d more\n", len(m.Files)-maxIndexedPaths)
			break
		}
		fmt.Fprintf(&b, "  - %s\n", filepath.Join(dir, sub, f.Path))
	}
	return b.String()
}

// contextSlug turns an item's name into a short directory name.
func contextSlug(name string) string {
	slug := strings.Trim(learningSlugUnsafe.ReplaceAllString(strings.ToLower(name), "-"), "-")
	if len(slug) > 40 {
		slug = strings.Trim(slug[:40], "-")
	}
	if slug == "" {
		return "item"
	}
	return slug
}

// contextKnowledge offers the OKF concepts inside the Run's context to the
// knowledge pack selection. Context that is not OKF is simply not a source.
func (w *Worker) contextKnowledge(dir string) []knowledge.Source {
	b, problems, err := okf.ReadBundle(contextKnowledgeSource, os.DirFS(dir))
	if err != nil || len(b.Concepts) == 0 {
		return nil
	}
	w.Log.Info("context carries OKF concepts", "concepts", len(b.Concepts), "other_documents", len(problems))
	return []knowledge.Source{{Name: contextKnowledgeSource, Bundle: b}}
}
