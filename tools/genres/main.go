// Command genres writes rsrc_windows_amd64.syso (icon, manifest, version
// info) so a plain `go build` produces a proper Windows executable.
//
//	go run ./tools/genres
package main

import (
	"log"
	"os"

	"github.com/tc-hib/winres"
	"github.com/tc-hib/winres/version"
)

const ver = "1.1.1"

func main() {
	rs := winres.ResourceSet{}

	f, err := os.Open("build/icon.ico")
	if err != nil {
		log.Fatal(err)
	}
	ico, err := winres.LoadICO(f)
	f.Close()
	if err != nil {
		log.Fatal(err)
	}
	// Wails looks up the window icon by resource ID 3.
	if err := rs.SetIcon(winres.ID(3), ico); err != nil {
		log.Fatal(err)
	}

	manifest, err := os.ReadFile("build/gobble.exe.manifest")
	if err != nil {
		log.Fatal(err)
	}
	m, err := winres.AppManifestFromXML(manifest)
	if err != nil {
		log.Fatal(err)
	}
	rs.SetManifest(m)

	var vi version.Info
	vi.SetFileVersion(ver)
	vi.SetProductVersion(ver)
	for k, v := range map[string]string{
		version.ProductName:      "Gobble",
		version.FileDescription:  "Gobble - extract big archives without double the space",
		version.CompanyName:      "HisokaDrip",
		version.LegalCopyright:   "MIT License",
		version.OriginalFilename: "Gobble.exe",
		version.InternalName:     "Gobble",
	} {
		if err := vi.Set(0x0409, k, v); err != nil {
			log.Fatal(err)
		}
	}
	rs.SetVersionInfo(vi)

	out, err := os.Create("rsrc_windows_amd64.syso")
	if err != nil {
		log.Fatal(err)
	}
	defer out.Close()
	if err := rs.WriteObject(out, winres.ArchAMD64); err != nil {
		log.Fatal(err)
	}
	log.Println("wrote rsrc_windows_amd64.syso")
}
