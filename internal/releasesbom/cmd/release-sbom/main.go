package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/ploeg-hq/ploeg/internal/releasesbom"
)

func fail(err error) {
	fmt.Fprintln(os.Stderr, "release-sbom:", err)
	os.Exit(1)
}

func main() {
	var r releasesbom.Release
	flag.StringVar(&r.Repository, "repository", "", "GitHub repository that publishes the release, owner/name")
	flag.StringVar(&r.Version, "version", "", "release version, without the v")
	flag.StringVar(&r.Commit, "commit", "", "commit the release is built from")
	created := flag.String("created", "", "creation time, RFC 3339")
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: release-sbom <flags> binaries <archive> <binary>... | chart <archive>")
		flag.PrintDefaults()
	}
	flag.Parse()
	at, err := time.Parse(time.RFC3339, *created)
	if err != nil {
		fail(err)
	}
	r.Created = at
	var sbom any
	switch args := flag.Args(); {
	case len(args) > 2 && args[0] == "binaries":
		sbom, err = releasesbom.Binaries(r, args[1], args[2:])
	case len(args) == 2 && args[0] == "chart":
		sbom, err = releasesbom.Chart(r, args[1])
	default:
		flag.Usage()
		os.Exit(2)
	}
	if err != nil {
		fail(err)
	}
	out := json.NewEncoder(os.Stdout)
	out.SetEscapeHTML(false)
	out.SetIndent("", "  ")
	if err := out.Encode(sbom); err != nil {
		fail(err)
	}
}
