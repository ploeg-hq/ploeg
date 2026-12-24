package releasesbom

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"testing"
	"time"
)

const (
	firstDigest  = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
	secondDigest = "sha256:2222222222222222222222222222222222222222222222222222222222222222"
)

var testRelease = Release{
	Repository: "ploeg-hq/ploeg",
	Version:    "0.2.0-rc.9",
	Commit:     "0123456789abcdef0123456789abcdef01234567",
	Created:    time.Date(2026, 12, 24, 12, 0, 0, 0, time.FixedZone("CET", 3600)),
}

func writeArchive(t *testing.T, name string, files map[string]string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zipped := gzip.NewWriter(f)
	archive := tar.NewWriter(zipped)
	for file, content := range files {
		if err := archive.WriteHeader(&tar.Header{Name: file, Mode: 0o644, Size: int64(len(content))}); err != nil {
			t.Fatal(err)
		}
		if _, err := archive.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	for _, closer := range []interface{ Close() error }{archive, zipped, f} {
		if err := closer.Close(); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

func decode(t *testing.T, sbom any) document {
	t.Helper()
	raw, err := json.Marshal(sbom)
	if err != nil {
		t.Fatal(err)
	}
	var doc document
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

func requireConsistent(t *testing.T, doc document, archive string) {
	t.Helper()
	if doc.SPDXVersion != "SPDX-2.3" || doc.DataLicense != "CC0-1.0" || doc.SPDXID != "SPDXRef-DOCUMENT" {
		t.Errorf("document header is %q, %q, %q", doc.SPDXVersion, doc.DataLicense, doc.SPDXID)
	}
	if doc.CreationInfo.Created != "2026-12-24T11:00:00Z" {
		t.Errorf("created %q is not the release's time in UTC", doc.CreationInfo.Created)
	}
	if strings.Contains(doc.DocumentNamespace, "#") {
		t.Errorf("namespace %q carries a fragment, which SPDX forbids", doc.DocumentNamespace)
	}
	content, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(content)
	if got := doc.Packages[0].Checksums; len(got) != 1 || got[0].Value != hex.EncodeToString(sum[:]) {
		t.Errorf("the described archive has checksums %v, want its sha256", got)
	}
	known := map[string]bool{doc.SPDXID: true}
	for _, p := range doc.Packages {
		if known[p.SPDXID] {
			t.Errorf("%s is described twice", p.SPDXID)
		}
		known[p.SPDXID] = true
		if p.VersionInfo == "" {
			t.Errorf("%s has no version", p.Name)
		}
	}
	for _, r := range doc.Relationships {
		if !known[r.Element] || !known[r.Related] {
			t.Errorf("relationship %v names a package the document does not describe", r)
		}
	}
}

func related(doc document, element, kind string) []string {
	var ids []string
	for _, r := range doc.Relationships {
		if r.Element == element && r.Type == kind {
			ids = append(ids, r.Related)
		}
	}
	return ids
}

func TestBinariesListsEveryModuleTheBinaryWasBuiltWith(t *testing.T) {
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	info, ok := debug.ReadBuildInfo()
	if !ok || len(info.Deps) == 0 {
		t.Fatal("the test binary carries no build information to compare with")
	}
	archive := writeArchive(t, "ploeg_0.2.0-rc.9_linux_amd64.tar.gz", map[string]string{"ploegd": "x"})

	sbom, err := Binaries(testRelease, archive, []string{binary})
	if err != nil {
		t.Fatal(err)
	}

	doc := decode(t, sbom)
	requireConsistent(t, doc, archive)
	contained := related(doc, doc.Packages[0].SPDXID, "CONTAINS")
	if len(contained) != 1 {
		t.Fatalf("the archive contains %v, want the one binary", contained)
	}
	purls := map[string]bool{}
	for _, p := range doc.Packages[2:] {
		purls[p.ExternalRefs[0].Locator] = true
	}
	want := []string{"pkg:golang/stdlib@" + strings.TrimPrefix(info.GoVersion, "go")}
	for _, dependency := range info.Deps {
		want = append(want, "pkg:golang/"+dependency.Path+"@"+dependency.Version)
	}
	for _, purl := range want {
		if !purls[purl] {
			t.Errorf("the SBOM does not list %s", purl)
		}
	}
	if got := related(doc, contained[0], "DEPENDS_ON"); len(got) != len(want) {
		t.Errorf("the binary depends on %d packages, want %d", len(got), len(want))
	}
}

func TestAReplacedModuleIsListedAsWhatWasLinked(t *testing.T) {
	module := linkedModule(&debug.Module{Path: "example.com/original", Version: "v1.0.0", Replace: &debug.Module{Path: "example.com/fork", Version: "v1.0.1"}})
	if got := module.ExternalRefs[0].Locator; got != "pkg:golang/example.com/fork@v1.0.1" {
		t.Errorf("a replaced module is listed as %s", got)
	}
}

func TestChartListsEveryImageItsValuesPin(t *testing.T) {
	archive := writeArchive(t, "ploeg-0.2.0-rc.9.tgz", map[string]string{
		"ploeg/charts/other/values.yaml": "image: {repository: registry.example/other, digest: \"\"}\n",
		"ploeg/values.yaml": "image: {repository: registry.example/ploegd, tag: \"\", digest: " + firstDigest + "}\n" +
			"worker:\n  image: {repository: registry.example/ploeg-worker, digest: " + secondDigest + "}\n" +
			"knowledge: {repository: somewhere}\n",
	})

	sbom, err := Chart(testRelease, archive)
	if err != nil {
		t.Fatal(err)
	}

	doc := decode(t, sbom)
	requireConsistent(t, doc, archive)
	images := map[string]string{}
	for _, p := range doc.Packages[1:] {
		images[p.Name] = "sha256:" + p.Checksums[0].Value
	}
	if len(images) != 2 || images["registry.example/ploegd"] != firstDigest || images["registry.example/ploeg-worker"] != secondDigest {
		t.Errorf("the chart depends on %v", images)
	}
	if got := related(doc, doc.Packages[0].SPDXID, "DEPENDS_ON"); len(got) != 2 {
		t.Errorf("the chart has %d dependencies, want 2", len(got))
	}
}

func TestAChartWithAnUnpinnedImageHasNoSBOM(t *testing.T) {
	for name, values := range map[string]string{
		"an image without a digest": "image: {repository: registry.example/ploegd, digest: \"\"}\n",
		"no image at all":           "replicas: 1\n",
	} {
		t.Run(name, func(t *testing.T) {
			archive := writeArchive(t, "ploeg-0.2.0-rc.9.tgz", map[string]string{"ploeg/values.yaml": values})
			if _, err := Chart(testRelease, archive); err == nil {
				t.Error("wrote an SBOM that leaves out what the chart runs")
			}
		})
	}
}

func TestAnIncompleteReleaseHasNoSBOM(t *testing.T) {
	archive := writeArchive(t, "ploeg-0.2.0-rc.9.tgz", map[string]string{"ploeg/values.yaml": "image: {repository: registry.example/ploegd, digest: " + firstDigest + "}\n"})
	withoutCommit := testRelease
	withoutCommit.Commit = ""
	if _, err := Chart(withoutCommit, archive); err == nil {
		t.Error("wrote an SBOM that names no commit")
	}
}
