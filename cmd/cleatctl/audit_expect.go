package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/cleat-team/cleat/internal/auditexpect"
)

func runAuditExpect(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("audit expect", flag.ContinueOnError)
	fs.SetOutput(stderr)
	accept := fs.Bool("accept-unchained-loss", false, "accept loss of audit rows outside the hash chains")
	paths := make(map[string]string)
	fs.Func("file", "schema=path to a full audit export (repeatable)", func(value string) error {
		schema, path, ok := strings.Cut(value, "=")
		if !ok || schema == "" || path == "" {
			return fmt.Errorf("expected schema=path")
		}
		if _, exists := paths[schema]; exists {
			return fmt.Errorf("duplicate schema %q", schema)
		}
		paths[schema] = path
		return nil
	})
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(stderr, "audit expect requires named flags")
		return 2
	}

	readers := make(map[string]io.Reader, len(paths))
	var files []*os.File
	defer func() {
		for _, file := range files {
			file.Close()
		}
	}()
	for schema, path := range paths {
		file, err := os.Open(path)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		files = append(files, file)
		readers[schema] = file
	}
	expectation, err := auditexpect.FromExports(readers)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if *accept {
		expectation = expectation.AcceptUnchainedLoss()
	}
	header, err := auditexpect.EncodeHeader(expectation)
	if err == nil {
		_, err = fmt.Fprintln(stdout, header)
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}
