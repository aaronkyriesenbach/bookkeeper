package main

import (
	"fmt"
	"os"
)

var version = "dev"

func main() {
	if _, err := fmt.Println("bookkeeper " + version); err != nil {
		os.Exit(1)
	}
}
