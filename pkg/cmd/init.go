// Package cmd holds the commands of muster's CLI. It reads the configuration and wires the adapters to the engine.
package cmd

import (
	"fmt"
	"log/slog"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/viper"
)

// BuildInfo is what the build says about the binary.
type BuildInfo struct {
	// Version is the version that "muster version" prints.
	Version string
	// AppName is the name of the application.
	AppName string
}

// intervals are the times between two looks of the commands. A zero one stands for its default; only tests set them.
type intervals struct {
	// workers, pullRequests, backlog and answers are how often "muster run" looks at each of them.
	workers      time.Duration
	pullRequests time.Duration
	backlog      time.Duration
	answers      time.Duration
	// answerPoll is how often "muster answer" looks at the log of a running muster.
	answerPoll time.Duration
}

type cmdFlags struct {
	version    string
	appName    string
	ConfigPath string `mapstructure:"config"`
	LogLevel   string `mapstructure:"log_level"`
	intervals  intervals
	TextFormat bool `mapstructure:"log_text"`
}

// InitCommand initializes the root command of the CLI application with its subcommands and flags.
func InitCommand(build BuildInfo) *cobra.Command {
	return initCommand(build, intervals{})
}

// initCommand is InitCommand with the intervals of the commands.
func initCommand(build BuildInfo, every intervals) *cobra.Command {
	flags := cmdFlags{
		version:   build.Version,
		appName:   build.AppName,
		intervals: every,
	}

	cmd := &cobra.Command{
		Use:   flags.appName,
		Short: "Orchestrates AI coding agents across GitHub issues and pull requests",
		Long:  "Orchestrates AI coding agents across GitHub issues and pull requests.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := setup(&flags); err != nil {
				return err
			}

			return cmd.Help()
		},
	}

	cmd.AddCommand(newVersionCommand(&flags))
	cmd.AddCommand(newSkillsCommand())
	cmd.AddCommand(newRunCommand(&flags))
	cmd.AddCommand(newPlanCommand(&flags))
	cmd.AddCommand(newStatusCommand(&flags))
	cmd.AddCommand(newAnswerCommand(&flags))

	cmd.PersistentFlags().StringVar(&flags.LogLevel, "log-level", "info", "log level (debug, info, warn, error)")
	cmd.PersistentFlags().BoolVar(&flags.TextFormat, "log-text", true, "log in text format, otherwise JSON")
	cmd.PersistentFlags().StringVar(&flags.ConfigPath, "config", "", "path to the configuration file (YAML or JSON)")

	for _, name := range []string{"log_level", "log_text"} {
		if err := viper.BindEnv(name); err != nil {
			slog.Error("failed to bind env var", "name", name, "error", err)
		}
	}

	viper.AutomaticEnv()

	if err := viper.Unmarshal(&flags); err != nil {
		slog.Error("failed to unmarshal env vars", "error", err)
	}

	return cmd
}

// setup initializes the logger and loads the configuration.
// It returns an error if either step fails.
func setup(flags *cmdFlags) error {
	if err := initLogger(flags); err != nil {
		return fmt.Errorf("failed to init logger: %w", err)
	}

	if _, err := loadConfig(flags); err != nil {
		return fmt.Errorf("failed to load config: %w", err)
	}

	return nil
}

// newVersionCommand creates the "version" subcommand, which prints the application version.
func newVersionCommand(flags *cmdFlags) *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print the version",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if _, err := fmt.Fprintln(cmd.OutOrStdout(), flags.version); err != nil {
				return fmt.Errorf("failed to print the version: %w", err)
			}

			return nil
		},
	}
}
