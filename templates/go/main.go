package main

import (
	"flag"
	"fmt"
	"io"
	"os"
)

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "__NAME__:", err)
		os.Exit(1)
	}
}

// run is the whole program, so that tests can call it like a shell does.
func run(args []string, out io.Writer) error {
	fl := flag.NewFlagSet("__NAME__", flag.ExitOnError)
	who := fl.String("name", "world", "who to greet")
	fl.Parse(args)

	_, err := fmt.Fprintf(out, "Hello, %s!\n", *who)
	return err
}
