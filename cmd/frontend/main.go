package main

import (
	"fmt"
	"os"
)

const version = "0.0.0-bootstrap"

func main() {
	fmt.Printf("VLX_PathFlow_frontend %s — Private Operations Map & Admin GUI\n", version)
	fmt.Println("Bootstrap scaffold initialized. See ARCHITECTURE.md and DEVELOPMENT_PLAN.md.")
	if len(os.Args) > 1 && (os.Args[1] == "--version" || os.Args[1] == "-v") {
		return
	}
}
