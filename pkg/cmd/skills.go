package cmd

import (
	"fmt"
	"io"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/ksysoev/muster/pkg/skills"
)

// newSkillsCommand creates the "skills" command, whose subcommands show the skills that muster brings. They need no
// configuration, repository or agent.
func newSkillsCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "skills",
		Short: "List and export the built-in skills",
		Long: "List the skills that muster brings, and export one as the start of your own.\n\n" +
			"The skills are part of the binary: no network access, repository or agent is needed.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
	}

	cmd.AddCommand(newSkillsListCommand(), newSkillsExportCommand())

	return cmd
}

// newSkillsListCommand creates the "skills list" command.
func newSkillsListCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "Print the name and description of each built-in skill",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cmd.SilenceUsage = true

			return printSkills(cmd.OutOrStdout())
		},
	}
}

// printSkills writes the name and description of each built-in skill to w, one skill per line.
func printSkills(w io.Writer) error {
	list, err := skills.List()
	if err != nil {
		return err
	}

	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)

	for _, skill := range list {
		_, _ = fmt.Fprintf(tw, "%s\t%s\n", skill.Name, skill.Description)
	}

	if err := tw.Flush(); err != nil {
		return fmt.Errorf("failed to print the skills: %w", err)
	}

	return nil
}

// newSkillsExportCommand creates the "skills export" command.
func newSkillsExportCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "export <name> <dir>",
		Short: "Copy a built-in skill to a directory",
		Long: "Copy a built-in skill, with its helper files, to <dir>/<name> and print the path of its skill file.\n\n" +
			"The files are the ones that \"muster run\" of the same binary gives its workers. Missing directories are\n" +
			"made. When <dir>/<name> exists already, the command fails and changes nothing.\n\n" +
			"The copy can be installed for an agent: export it to the directory where the agent looks for skills, such\n" +
			"as ~/.claude/skills or ~/.kiro/skills. The skill relies on rules that \"muster run\" tells its workers: where\n" +
			"the notes go, what log.md and result.md look like and how to ask the user something. For sessions that you\n" +
			"start yourself, write them into the copy.",
		Example: "  muster skills export implement-issue ./skills",
		Args:    cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			cmd.SilenceUsage = true

			path, err := skills.Export(args[0], args[1])
			if err != nil {
				return err
			}

			if _, err := fmt.Fprintln(cmd.OutOrStdout(), path); err != nil {
				return fmt.Errorf("failed to print the path of the skill: %w", err)
			}

			return nil
		},
	}
}
