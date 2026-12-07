package gui

import (
	"os"
	"strings"
	"syscall"

	"golang.org/x/sys/windows/registry"
)

// relaunchWith は、OS の通知を押してアプリを起動し直すときのコマンドに args を付ける(Wails が通知の準備で
// 書いたコマンドは引数を持たないので、-data で開いたデータフォルダではなく既定の場所を開いてしまうため)。
// 最後に起動したものの args が効く。
func relaunchWith(appName string, args []string) error {
	k, err := registry.OpenKey(registry.CURRENT_USER, `Software\Classes\AppUserModelId\`+appName, registry.QUERY_VALUE)
	if err != nil {
		return err
	}
	guid, _, err := k.GetStringValue("CustomActivator")
	k.Close()
	if err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := []string{syscall.EscapeArg(exe)}
	for _, a := range args {
		cmd = append(cmd, syscall.EscapeArg(a))
	}
	k, _, err = registry.CreateKey(registry.CURRENT_USER, `Software\Classes\CLSID\`+guid+`\LocalServer32`, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	return k.SetStringValue("", strings.Join(cmd, " ")+" %1")
}
