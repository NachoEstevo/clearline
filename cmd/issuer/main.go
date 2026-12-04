package main

import (
	"fmt"
	"os"
)

func main() {
	mode := "api"
	if len(os.Args) > 1 {
		mode = os.Args[1]
	}

	switch mode {
	case "api", "worker":
		fmt.Printf("clearline issuer starting in %s mode (Milestone 1 runtime pending)\n", mode)
	default:
		fmt.Fprintf(os.Stderr, "usage: issuer <api|worker>\n")
		os.Exit(2)
	}
}
