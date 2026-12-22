// Command ghostwriter drafts and revises song lyrics against any
// OpenAI-compatible endpoint, keeping per-song inference near zero cost.
//
// Usage, configuration, and the on-disk song format are documented in README.md
// and in the package comments under internal/.
package main

import (
	"errors"
	"fmt"
	"os"

	"github.com/drhythm/ghostwriter/internal/cli"
)

func main() {
	if err := cli.Execute(); err != nil {
		var exit *cli.ExitError
		if errors.As(err, &exit) {
			os.Exit(exit.Code)
		}
		fmt.Fprintf(os.Stderr, "ghostwriter: %v\n", err)
		os.Exit(1)
	}
}
