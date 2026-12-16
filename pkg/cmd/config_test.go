package cmd

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLoadConfig(t *testing.T) {
	tests := []struct {
		name        string
		fileName    string
		configData  string
		writeFile   bool
		expectError bool
	}{
		{name: "valid YAML file", fileName: "config.yaml", configData: "{}\n", writeFile: true},
		{name: "valid JSON file", fileName: "config.json", configData: "{}", writeFile: true},
		{name: "missing config file", fileName: "config.yaml", expectError: true},
		{name: "unparseable YAML file", fileName: "config.yaml", configData: "invalid: [yaml", writeFile: true, expectError: true},
		{name: "unparseable JSON file", fileName: "config.json", configData: "{invalid", writeFile: true, expectError: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			configPath := filepath.Join(t.TempDir(), tt.fileName)

			if tt.writeFile {
				require.NoError(t, os.WriteFile(configPath, []byte(tt.configData), 0o600))
			}

			cfg, err := loadConfig(&cmdFlags{ConfigPath: configPath})

			if tt.expectError {
				require.Error(t, err)
				assert.Nil(t, cfg)

				return
			}

			require.NoError(t, err)
			assert.NotNil(t, cfg)
		})
	}
}

func TestLoadConfig_EmptyPath(t *testing.T) {
	cfg, err := loadConfig(&cmdFlags{})

	require.NoError(t, err)
	assert.NotNil(t, cfg)
}
