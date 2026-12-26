// The CLI for tests that start it as a program: cmd/reposwarm, but its network
// ends at this machine, as in the tests themselves.
package main

import (
	"github.com/reposwarm/reposwarm-cli/internal/commands"
	"github.com/reposwarm/reposwarm-cli/internal/testguard"
)

func main() {
	testguard.StayLocal()
	commands.Execute("dev")
}
