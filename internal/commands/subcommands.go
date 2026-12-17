package commands

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/reposwarm/reposwarm-cli/internal/api"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// errUnknownSubcommand marks a word that names no subcommand of a group.
var errUnknownSubcommand = errors.New("unknown command")

// requireKnownSubcommands is the one rule for every group under the root (a
// command with subcommands and no action of its own): with no word it prints
// help and exits 0 as before; with a word that names no subcommand it fails,
// naming the word and the group. Cobra alone shows help and exits 0 for such
// a word under any group but the root. The root keeps cobra's own check,
// which fails before -v/--version and keeps "help <topic>" working.
func requireKnownSubcommands(root *cobra.Command) {
	// A group now has an action; keep its help without a "[flags]" use line.
	root.SetUsageTemplate(strings.Replace(root.UsageTemplate(),
		"{{if .Runnable}}", "{{if and .Runnable (not .HasAvailableSubCommands)}}", 1))
	var walk func(c *cobra.Command)
	walk = func(c *cobra.Command) {
		if c.HasParent() && c.HasSubCommands() && !c.Runnable() {
			c.Args = cobra.ArbitraryArgs
			c.RunE = unknownSubcommand
		}
		for _, sub := range c.Commands() {
			walk(sub)
		}
	}
	walk(root)
}

// unknownSubcommand is a group's action: help for no word, else an error.
// The word is echoed cleaned and cut (api.SafeText).
func unknownSubcommand(cmd *cobra.Command, args []string) error {
	if len(args) == 0 {
		return pflag.ErrHelp // cobra prints help and exits 0, as for any group before
	}
	word := args[0]
	hint := fmt.Sprintf("run '%s --help' for its subcommands", cmd.CommandPath())
	if sub, _, err := cmd.Find([]string{word}); err == nil && sub != cmd {
		hint = "a word after -- is not read as a subcommand; drop the --"
	} else if s := suggestSubcommands(cmd, word); len(s) > 0 {
		hint = fmt.Sprintf("did you mean %s? (%s)", strings.Join(s, ", "), hint)
	}
	return fmt.Errorf("%w %q for %q; %s", errUnknownSubcommand, api.SafeText(word), cmd.CommandPath(), hint)
}

// suggestSubcommands is cobra's suggestion list (edit distance 2 as cobra
// uses for the root, case and prefix) plus any subcommand whose name starts
// the word, so "server-show" suggests "server".
func suggestSubcommands(cmd *cobra.Command, word string) []string {
	if strings.TrimSpace(word) == "" {
		return nil // cobra's prefix match would name every subcommand
	}
	if cmd.SuggestionsMinimumDistance <= 0 {
		cmd.SuggestionsMinimumDistance = 2
	}
	out := cmd.SuggestionsFor(word)
	lower := strings.ToLower(word)
	for _, sub := range cmd.Commands() {
		name := sub.Name()
		if sub.IsAvailableCommand() && strings.HasPrefix(lower, strings.ToLower(name)) && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out
}
