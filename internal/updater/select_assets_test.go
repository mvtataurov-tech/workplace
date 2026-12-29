package updater

import (
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Имя ассета не зависит от того, переименовал ли пользователь скачанный файл.
func TestSelectAssetsBinaryName(t *testing.T) {
	platform := "-" + runtime.GOOS + "-" + runtime.GOARCH
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".exe"
	}
	want := "workplace-web" + platform + ext
	release := &ReleaseInfo{TagName: "v1.0.0", Assets: []Asset{
		{Name: want}, {Name: want + ".minisig"},
	}}

	for _, name := range []string{"workplace-web" + ext, want} {
		t.Run(name, func(t *testing.T) {
			bin, sig, err := selectAssets(release, filepath.Join("dir", name))
			require.NoError(t, err)
			assert.Equal(t, want, bin.Name)
			assert.Equal(t, want+".minisig", sig.Name)
		})
	}

	t.Run("чужой суффикс платформы не отбрасывается", func(t *testing.T) {
		_, _, err := selectAssets(release, filepath.Join("dir", "workplace-web-plan9-mips"+ext))
		assert.Error(t, err)
	})
}
