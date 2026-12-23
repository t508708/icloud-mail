package main

import (
	"fmt"
	"os"

	"icloud-api/internal/config"
	"icloud-api/internal/deviceruntime"
)

func main() {
	cfg, err := config.Load()
	if err == nil {
		err = deviceruntime.Run(cfg)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
