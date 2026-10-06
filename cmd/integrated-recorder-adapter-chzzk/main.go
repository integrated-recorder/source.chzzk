package main

import (
	"fmt"
	"os"

	"github.com/integrated-recorder/adapter-sdk-go/adapter"
	"github.com/integrated-recorder/source.chzzk/internal/chzzk"
)

func main() {
	if err := adapter.Serve(chzzk.NewAdapter()); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "CHZZK adapter stopped")
		os.Exit(1)
	}
}
