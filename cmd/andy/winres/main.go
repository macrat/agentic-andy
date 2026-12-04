// winres は、Windows の実行ファイルに入れるアイコンとマニフェスト(.syso)を作る。go generate ./cmd/andy で動かす。
package main

import (
	"image/png"
	"log"
	"os"

	"github.com/tc-hib/winres"
)

func main() {
	f, err := os.Open("../../internal/gui/icon.png")
	if err != nil {
		log.Fatal(err)
	}
	img, err := png.Decode(f)
	if err != nil {
		log.Fatal(err)
	}
	icon, err := winres.NewIconFromResizedImage(img, []int{256, 64, 48, 32, 16})
	if err != nil {
		log.Fatal(err)
	}
	var rs winres.ResourceSet
	if err := rs.SetIcon(winres.Name("APP"), icon); err != nil {
		log.Fatal(err)
	}
	rs.SetManifest(winres.AppManifest{
		DPIAwareness:        winres.DPIPerMonitorV2,
		UseCommonControlsV6: true,
		LongPathAware:       true,
	})
	for arch, name := range map[winres.Arch]string{winres.ArchAMD64: "rsrc_windows_amd64.syso", winres.ArchARM64: "rsrc_windows_arm64.syso"} {
		out, err := os.Create(name)
		if err != nil {
			log.Fatal(err)
		}
		if err := rs.WriteObject(out, arch); err != nil {
			log.Fatal(err)
		}
		if err := out.Close(); err != nil {
			log.Fatal(err)
		}
	}
}
