package main

import (
	"flag"
	"log"
	"path/filepath"
	"slim/internal/overlay"
)

func main() {
	in := flag.String("in", "", "base PE")
	assets := flag.String("assets", "../.assets", "asset directory")
	out := flag.String("out", "bin/codex-clone.exe", "destination")
	flag.Parse()
	if err := overlay.Pack(*in, filepath.Join(*assets, "rg.exe"), *out); err != nil {
		log.Fatal(err)
	}
}
