package venom

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDumpFilenameShortNameUnchanged(t *testing.T) {
	assert.Equal(t, "my-suite.my-test.testcase.1.step.2.0.dump.json", dumpFilename("my suite", "My Test", 1, 2, 0))
}

func TestDumpFilenameLongNameIsWritable(t *testing.T) {
	longName := strings.Repeat("This name is too long ", 20)
	name := dumpFilename("some-suite", longName, 3, 4, 5)

	assert.LessOrEqual(t, len(name), maxFilenameLength)
	assert.True(t, strings.HasSuffix(name, ".testcase.3.step.4.5.dump.json"))
	require.NoError(t, os.WriteFile(filepath.Join(t.TempDir(), name), []byte("{}"), 0o644))
}
