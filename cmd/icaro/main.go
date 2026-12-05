package main

import (
	"os"

	"icaro/internal/cli"
	"icaro/internal/localcmd"
)

func main() {
	os.Exit(cli.Main(os.Args[1:], localcmd.Commands()...))
}
