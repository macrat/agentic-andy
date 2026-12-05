package cli

import (
	"testing"

	"github.com/zalando/go-keyring"
)

// keyringMock は OS のキーチェーンの代わりにメモリを使わせる。
func keyringMock(t *testing.T) {
	t.Helper()
	keyring.MockInit()
}
