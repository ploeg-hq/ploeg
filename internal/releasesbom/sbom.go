// Package releasesbom writes the SPDX 2.3 documents a release attaches for
// its binary archive and its chart archive. The images carry their own SBOM as
// a BuildKit attestation.
package releasesbom

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"sort"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

// Release names the release a document belongs to.
type Release struct {
	Repository string
	Version    string
	Commit     string
	Created    time.Time
}

type document struct {
	SPDXVersion       string         `json:"spdxVersion"`
	DataLicense       string         `json:"dataLicense"`
	SPDXID            string         `json:"SPDXID"`
	Name              string         `json:"name"`
	DocumentNamespace string         `json:"documentNamespace"`
	CreationInfo      creationInfo   `json:"creationInfo"`
	Packages          []*spdxPackage `json:"packages"`
	Relationships     []relationship `json:"relationships"`
}

type creationInfo struct {
	Created  string   `json:"created"`
	Creators []string `json:"creators"`
}

type spdxPackage struct {
	SPDXID           string        `json:"SPDXID"`
	Name             string        `json:"name"`
	VersionInfo      string        `json:"versionInfo"`
	PackageFileName  string        `json:"packageFileName,omitempty"`
	Supplier         string        `json:"supplier"`
	DownloadLocation string        `json:"downloadLocation"`
	SourceInfo       string        `json:"sourceInfo,omitempty"`
	FilesAnalyzed    bool          `json:"filesAnalyzed"`
	LicenseConcluded string        `json:"licenseConcluded"`
	LicenseDeclared  string        `json:"licenseDeclared"`
	CopyrightText    string        `json:"copyrightText"`
	Checksums        []checksum    `json:"checksums,omitempty"`
	ExternalRefs     []externalRef `json:"externalRefs,omitempty"`
}

type checksum struct {
	Algorithm string `json:"algorithm"`
	Value     string `json:"checksumValue"`
}

type externalRef struct {
	Category string `json:"referenceCategory"`
	Type     string `json:"referenceType"`
	Locator  string `json:"referenceLocator"`
}

type relationship struct {
	Element string `json:"spdxElementId"`
	Type    string `json:"relationshipType"`
	Related string `json:"relatedSpdxElement"`
}

const (
	documentID  = "SPDXRef-DOCUMENT"
	supplier    = "Organization: ploeg-hq"
	ownLicense  = "Apache-2.0"
	noAssertion = "NOASSERTION"
)

var (
	outsideSPDXID = regexp.MustCompile(`[^A-Za-z0-9.-]+`)
	imageDigest   = regexp.MustCompile(`^sha256:([a-f0-9]{64})$`)
)

func identifier(kind, name string) string {
	return "SPDXRef-" + kind + "-" + outsideSPDXID.ReplaceAllString(name, "-")
}

func packageURL(purl string) []externalRef {
	return []externalRef{{Category: "PACKAGE-MANAGER", Type: "purl", Locator: purl}}
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func newDocument(r Release, archive string) (*document, *spdxPackage, error) {
	if r.Repository == "" || r.Version == "" || r.Commit == "" || r.Created.IsZero() {
		return nil, nil, errors.New("a release SBOM needs the repository, version, commit and creation time")
	}
	sum, err := fileSHA256(archive)
	if err != nil {
		return nil, nil, err
	}
	name := filepath.Base(archive)
	download := fmt.Sprintf("https://github.com/%s/releases/download/v%s/%s", r.Repository, r.Version, name)
	subject := &spdxPackage{
		SPDXID:           identifier("Archive", name),
		Name:             name,
		VersionInfo:      r.Version,
		PackageFileName:  name,
		Supplier:         supplier,
		DownloadLocation: download,
		SourceInfo:       fmt.Sprintf("built from https://github.com/%s at commit %s", r.Repository, r.Commit),
		LicenseConcluded: noAssertion,
		LicenseDeclared:  ownLicense,
		CopyrightText:    noAssertion,
		Checksums:        []checksum{{Algorithm: "SHA256", Value: sum}},
	}
	return &document{
		SPDXVersion:       "SPDX-2.3",
		DataLicense:       "CC0-1.0",
		SPDXID:            documentID,
		Name:              name,
		DocumentNamespace: download + ".spdx.json/" + sum,
		CreationInfo: creationInfo{
			Created:  r.Created.UTC().Format(time.RFC3339),
			Creators: []string{supplier, "Tool: " + r.Repository + "/internal/releasesbom-" + r.Version},
		},
		Packages:      []*spdxPackage{subject},
		Relationships: []relationship{{Element: documentID, Type: "DESCRIBES", Related: subject.SPDXID}},
	}, subject, nil
}

// Binaries describes the archive that holds the given Go binaries: each binary
// and every module and toolchain its build information names.
func Binaries(r Release, archive string, binaries []string) (any, error) {
	doc, subject, err := newDocument(r, archive)
	if err != nil {
		return nil, err
	}
	if len(binaries) == 0 {
		return nil, errors.New("no binary to describe")
	}
	modules := map[string]*spdxPackage{}
	uses := map[relationship]bool{}
	for _, path := range binaries {
		info, err := buildinfo.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		sum, err := fileSHA256(path)
		if err != nil {
			return nil, err
		}
		name := filepath.Base(path)
		binary := &spdxPackage{
			SPDXID:           identifier("Binary", name),
			Name:             name,
			VersionInfo:      r.Version,
			PackageFileName:  name,
			Supplier:         supplier,
			DownloadLocation: subject.DownloadLocation,
			LicenseConcluded: noAssertion,
			LicenseDeclared:  ownLicense,
			CopyrightText:    noAssertion,
			Checksums:        []checksum{{Algorithm: "SHA256", Value: sum}},
			ExternalRefs:     packageURL("pkg:golang/" + info.Main.Path + "@v" + r.Version + "#" + strings.TrimPrefix(info.Path, info.Main.Path+"/")),
		}
		doc.Packages = append(doc.Packages, binary)
		doc.Relationships = append(doc.Relationships, relationship{subject.SPDXID, "CONTAINS", binary.SPDXID})
		linked := []*spdxPackage{goModule("stdlib", strings.TrimPrefix(info.GoVersion, "go"))}
		for _, dependency := range info.Deps {
			linked = append(linked, linkedModule(dependency))
		}
		for _, module := range linked {
			modules[module.SPDXID] = module
			uses[relationship{binary.SPDXID, "DEPENDS_ON", module.SPDXID}] = true
		}
	}
	for _, id := range sortedKeys(modules) {
		doc.Packages = append(doc.Packages, modules[id])
	}
	doc.Relationships = append(doc.Relationships, sortedRelationships(uses)...)
	return doc, nil
}

func linkedModule(dependency *debug.Module) *spdxPackage {
	if dependency.Replace != nil {
		dependency = dependency.Replace
	}
	return goModule(dependency.Path, dependency.Version)
}

func goModule(path, version string) *spdxPackage {
	download := noAssertion
	if path != "stdlib" {
		download = "https://proxy.golang.org/" + path + "/@v/" + version + ".zip"
	}
	return &spdxPackage{
		SPDXID:           identifier("GoModule", path+"-"+version),
		Name:             path,
		VersionInfo:      version,
		Supplier:         noAssertion,
		DownloadLocation: download,
		LicenseConcluded: noAssertion,
		LicenseDeclared:  noAssertion,
		CopyrightText:    noAssertion,
		ExternalRefs:     packageURL("pkg:golang/" + path + "@" + version),
	}
}

// Chart describes a packaged chart: the archive and every image its default
// values pin by digest.
func Chart(r Release, archive string) (any, error) {
	doc, subject, err := newDocument(r, archive)
	if err != nil {
		return nil, err
	}
	values, err := chartValues(archive)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", archive, err)
	}
	images := map[string]*spdxPackage{}
	if err := collectImages(values, r.Version, images); err != nil {
		return nil, fmt.Errorf("%s: %w", archive, err)
	}
	if len(images) == 0 {
		return nil, fmt.Errorf("%s pins no image by digest", archive)
	}
	for _, id := range sortedKeys(images) {
		doc.Packages = append(doc.Packages, images[id])
		doc.Relationships = append(doc.Relationships, relationship{subject.SPDXID, "DEPENDS_ON", id})
	}
	return doc, nil
}

func chartValues(archive string) (map[string]any, error) {
	f, err := os.Open(archive)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	unzipped, err := gzip.NewReader(f)
	if err != nil {
		return nil, err
	}
	files := tar.NewReader(unzipped)
	for {
		header, err := files.Next()
		if errors.Is(err, io.EOF) {
			return nil, errors.New("holds no values.yaml")
		}
		if err != nil {
			return nil, err
		}
		if strings.Count(header.Name, "/") != 1 || !strings.HasSuffix(header.Name, "/values.yaml") {
			continue
		}
		values := map[string]any{}
		return values, yaml.NewDecoder(files).Decode(&values)
	}
}

func collectImages(node any, version string, images map[string]*spdxPackage) error {
	switch value := node.(type) {
	case map[string]any:
		if repository, ok := value["repository"].(string); ok && repository != "" {
			if _, isImage := value["digest"]; isImage {
				image, err := pinnedImage(repository, fmt.Sprint(value["digest"]), version)
				if err != nil {
					return err
				}
				images[image.SPDXID] = image
			}
		}
		for _, child := range value {
			if err := collectImages(child, version, images); err != nil {
				return err
			}
		}
	case []any:
		for _, child := range value {
			if err := collectImages(child, version, images); err != nil {
				return err
			}
		}
	}
	return nil
}

func pinnedImage(repository, digest, version string) (*spdxPackage, error) {
	match := imageDigest.FindStringSubmatch(digest)
	if match == nil {
		return nil, fmt.Errorf("%s has no digest", repository)
	}
	name := repository[strings.LastIndex(repository, "/")+1:]
	return &spdxPackage{
		SPDXID:           identifier("Image", repository),
		Name:             repository,
		VersionInfo:      version,
		Supplier:         supplier,
		DownloadLocation: noAssertion,
		LicenseConcluded: noAssertion,
		LicenseDeclared:  noAssertion,
		CopyrightText:    noAssertion,
		Checksums:        []checksum{{Algorithm: "SHA256", Value: match[1]}},
		ExternalRefs: packageURL(fmt.Sprintf("pkg:oci/%s@%s?repository_url=%s&tag=%s",
			name, url.QueryEscape(digest), url.QueryEscape(repository), url.QueryEscape(version))),
	}, nil
}

func sortedKeys(packages map[string]*spdxPackage) []string {
	keys := make([]string, 0, len(packages))
	for key := range packages {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func sortedRelationships(set map[relationship]bool) []relationship {
	relationships := make([]relationship, 0, len(set))
	for r := range set {
		relationships = append(relationships, r)
	}
	sort.Slice(relationships, func(i, j int) bool {
		a, b := relationships[i], relationships[j]
		if a.Element != b.Element {
			return a.Element < b.Element
		}
		return a.Related < b.Related
	})
	return relationships
}
