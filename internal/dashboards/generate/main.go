// Command generate writes the agent dashboards into the Helm chart.
package main

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/ploeg-hq/ploeg/internal/dashboards"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: generate <directory>")
		os.Exit(2)
	}
	for _, board := range dashboards.All() {
		content, err := board.JSON()
		if err == nil {
			err = os.WriteFile(filepath.Join(os.Args[1], board.UID+".json"), content, 0o644)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
}
