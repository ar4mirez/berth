// Command imagetag prints the content hash berth tags its image with (berth/claude-env:<hash>),
// for the release workflow, which publishes the same image/ under that hash (#41). `imagetag
// egress` prints berth-egress's, and `imagetag egress-context <dir>` writes its build context.
package main

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/ar4mirez/berth/internal/assets"
	"github.com/ar4mirez/berth/internal/host/local"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 2 && args[0] == "egress-context" {
		// <dir>/berth is what berth writes under a state root; its egress folder is the context.
		set, err := assets.Materialize(local.New().FS, args[1])
		if err != nil {
			return err
		}
		fmt.Println(set.EgressDir)
		return nil
	}
	set, err := assets.Embedded("/")
	if err != nil {
		return err
	}
	tag := set.Tag
	if len(args) == 1 && args[0] == "egress" {
		tag = set.EgressTag
	} else if len(args) != 0 {
		return errors.New("usage: imagetag [egress | egress-context <dir>]")
	}
	_, hash, _ := strings.Cut(tag, ":")
	fmt.Println(hash)
	return nil
}
