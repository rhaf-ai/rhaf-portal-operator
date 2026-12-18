// Copyright 2026 The RHAF Portal Operator Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/spf13/pflag"
	"k8s.io/client-go/transport"

	"github.com/rhaf-ai/rhaf-portal-operator/internal/rhaf"
)

const (
	exitFailure = 1
	exitUsage   = 2
	exitAbsent  = 3
)

const help = `Test the Portal Core management API.

Usage:
  rhaf-portal-cli list [--verbose] --core-url URL
  rhaf-portal-cli get NAME [--verbose] --core-url URL
  rhaf-portal-cli delete NAME --core-url URL
  rhaf-portal-cli catalog --core-url URL
  rhaf-portal-cli create NAME --core-url URL --address URL --namespace-base BASE
  rhaf-portal-cli replace NAME --core-url URL --address URL --namespace-base BASE

--core-url selects the Core management listener.
--insecure skips HTTPS certificate verification for disposable Core.
--address is an MCP endpoint reachable from Core.
--namespace-base is required for writes. Keep the same base when replacing.
--verbose shows additional fields for get and list.
Use --label KEY=VALUE (repeatable), --discovery-binding NAME and --invocation-binding NAME
with create and replace. Replace keeps omitted settings. Labels replace the entire set.
Place flags before or after the command or forward name.

Examples:
  rhaf-portal-cli --core-url http://127.0.0.1:18080 list --verbose
  rhaf-portal-cli get demo --verbose --core-url http://127.0.0.1:18080
  rhaf-portal-cli create demo --core-url http://127.0.0.1:18080 --address http://mcp-fixture:8080/mcp --namespace-base demo --label team=dev --discovery-binding reader --invocation-binding caller
  rhaf-portal-cli replace demo --core-url http://127.0.0.1:18080 --address http://mcp-fixture-v2:8080/mcp --namespace-base demo
  rhaf-portal-cli delete demo --core-url http://127.0.0.1:18080
  rhaf-portal-cli catalog --core-url http://127.0.0.1:18080

Exit codes: 0 success, 1 request or output failure, 2 invalid usage, 3 forward confirmed absent.
`

var errForwardAbsent = errors.New("forward is absent")

func main() {
	os.Exit(run(context.Background(), os.Args[1:], os.Stdout, os.Stderr))
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		return printHelp(stdout, stderr)
	}

	options, err := parseArgs(args)
	if errors.Is(err, pflag.ErrHelp) {
		return printHelp(stdout, stderr)
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "rhaf-portal-cli: %v. Run rhaf-portal-cli --help for usage.\n", err)

		return exitUsage
	}

	command := options.command
	client, err := newClient(options)
	if err != nil {
		return reportFailure(stderr, command, err)
	}
	desired := options.forward
	switch command {
	case "get":
		forward, err := client.Get(ctx, desired.Name)
		if err != nil {
			return reportFailure(stderr, command, err)
		}
		if forward == nil {
			return reportAbsent(stderr, desired.Name)
		}

		return reportFailure(stderr, command, printForward(stdout, forward, options.verbose))
	case "catalog":
		err = catalog(ctx, stdout, client)
	case "delete":
		err = deleteForward(ctx, stdout, client, desired.Name)
	case "list":
		err = list(ctx, stdout, client, options.verbose)
	case "create":
		err = client.Create(ctx, desired)
	case "replace":
		err = replace(ctx, client, desired)
	}
	if errors.Is(err, errForwardAbsent) {
		return reportAbsent(stderr, desired.Name)
	}
	if err == nil && (command == "create" || command == "replace") {
		_, err = fmt.Fprintf(stdout, "%s %q: %s\n", command, desired.Name, rhaf.StateActive)
	}

	return reportFailure(stderr, command, err)
}

func printHelp(stdout, stderr io.Writer) int {
	if _, err := io.WriteString(stdout, help); err != nil {
		_, _ = fmt.Fprintf(stderr, "rhaf-portal-cli: could not write help: %v. Check stdout or its redirection.\n", err)

		return exitFailure
	}

	return 0
}

func replace(ctx context.Context, client *rhaf.Client, desired rhaf.ForwardRequest) error {
	current, err := client.Get(ctx, desired.Name)
	if err != nil {
		return err
	}
	if current == nil {
		return errForwardAbsent
	}
	// Core already omits its lifecycle labels from the read response.
	if desired.Labels == nil {
		desired.Labels = current.Labels
	}
	if desired.CredentialBindings.Discovery == "" {
		desired.CredentialBindings.Discovery = current.CredentialBindings.Discovery
	}
	if desired.CredentialBindings.Invocation == "" {
		desired.CredentialBindings.Invocation = current.CredentialBindings.Invocation
	}

	err = client.Replace(ctx, desired)
	var status *rhaf.StatusError
	if !errors.As(err, &status) || status.Code != http.StatusNotFound {
		return err
	}
	// The forward can disappear after the first read. An item 404 alone
	// can also come from a missing route, so use Get's absence check again.
	current, readErr := client.Get(ctx, desired.Name)
	if readErr != nil {
		return fmt.Errorf("%w; could not verify absence: %w", err, readErr)
	}
	if current == nil {
		return errForwardAbsent
	}

	return err
}

func reportAbsent(stderr io.Writer, name string) int {
	_, _ = fmt.Fprintf(stderr, "rhaf-portal-cli: forward %q is absent. Use list to see existing forwards.\n", name)

	return exitAbsent
}

type commandOptions struct {
	command  string
	coreURL  string
	insecure bool
	verbose  bool
	forward  rhaf.ForwardRequest
}

func parseArgs(args []string) (commandOptions, error) {
	var options commandOptions
	desired := &options.forward
	flags := pflag.NewFlagSet("rhaf-portal-cli", pflag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.StringVar(&options.coreURL, "core-url", "", "Core management base URL")
	flags.BoolVar(&options.insecure, "insecure", false, "skip HTTPS certificate verification")
	flags.StringVar(&desired.Address, "address", "", "MCP endpoint address")
	flags.StringVar(&desired.NamespaceBase, "namespace-base", "", "namespace base")
	flags.BoolVar(&options.verbose, "verbose", false, "show additional fields")
	labels := flags.StringArray("label", nil, "forward label KEY=VALUE")
	flags.StringVar(&desired.CredentialBindings.Discovery, "discovery-binding", "", "discovery binding name")
	flags.StringVar(&desired.CredentialBindings.Invocation, "invocation-binding", "", "invocation binding name")
	if err := flags.Parse(args); err != nil {
		return options, err
	}
	options.command = flags.Arg(0)
	switch options.command {
	case "":
		return options, errors.New("specify a command")
	case "help":
		return options, pflag.ErrHelp
	case "create", "replace":
		if strings.TrimSpace(desired.Address) == "" || strings.TrimSpace(desired.NamespaceBase) == "" {
			return options, errors.New("specify both --address and --namespace-base")
		}
		if err := parseWriteFlags(flags, desired, *labels); err != nil {
			return options, err
		}
	case "list", "get", "delete", "catalog":
		for _, name := range []string{"address", "namespace-base", "label", "discovery-binding", "invocation-binding"} {
			if flags.Changed(name) {
				return options, fmt.Errorf("--%s is only valid for create and replace", name)
			}
		}
	default:
		return options, fmt.Errorf("unknown command %q", options.command)
	}

	if flags.Changed("verbose") && options.command != "get" && options.command != "list" {
		return options, errors.New("--verbose is only valid for get and list")
	}
	collection := options.command == "list" || options.command == "catalog"
	switch {
	case collection && flags.NArg() != 1:
		return options, fmt.Errorf("%s takes no forward name", options.command)
	case !collection && (flags.NArg() != 2 || flags.Arg(1) == ""):
		return options, errors.New("specify one forward name")
	}
	desired.Name = flags.Arg(1)

	return options, options.validateCoreURL()
}

func (options commandOptions) validateCoreURL() error {
	const usage = "set --core-url to an HTTP(S) management base URL without credentials, query, or fragment"
	parsed, err := url.Parse(options.coreURL)
	if err != nil {
		// Drop the url.Error wrapper: it contains the address, which can contain credentials.
		return fmt.Errorf("%s: %w", usage, errors.Unwrap(err))
	}
	if (parsed.Scheme != "http" && parsed.Scheme != "https") ||
		parsed.Hostname() == "" || parsed.User != nil || strings.ContainsAny(options.coreURL, "?#") {
		return errors.New(usage)
	}
	if options.insecure && parsed.Scheme != "https" {
		return errors.New("--insecure requires an HTTPS --core-url")
	}

	return nil
}

func newClient(options commandOptions) (*rhaf.Client, error) {
	if !options.insecure {
		return rhaf.New(options.coreURL, nil), nil
	}
	httpTransport, err := transport.New(&transport.Config{TLS: transport.TLSConfig{Insecure: true}})
	if err != nil {
		return nil, fmt.Errorf("configure HTTPS transport: %w", err)
	}

	return rhaf.New(options.coreURL, &http.Client{Transport: httpTransport}), nil
}

func reportFailure(stderr io.Writer, command string, err error) int {
	if err == nil {
		return 0
	}
	hint := "Check --core-url and confirm the Core management listener serves the requested API."
	var status *rhaf.StatusError
	if command == "delete" && errors.As(err, &status) {
		switch status.Code {
		case http.StatusConflict:
			hint = "Use get to check the forward identity and state before retrying."
		case http.StatusInternalServerError:
			hint = "Check Core logs and verify the forward state before retrying."
		case http.StatusGatewayTimeout:
			hint = "Use list and get to check whether cleanup completed before retrying."
		}
	}
	if (command == "create" || command == "replace") && errors.As(err, &status) {
		switch status.Code {
		case http.StatusBadRequest:
			hint = "Check the forward name, --address, and --namespace-base."
		case http.StatusAccepted, http.StatusConflict, http.StatusNotFound:
			hint = "Use list and get to inspect the forward state before retrying."
		case http.StatusBadGateway:
			if command == "replace" && status.Method == http.MethodPut {
				hint = "Check that Core can reach the MCP endpoint in --address and complete discovery."
			}
		}
	}
	_, _ = fmt.Fprintf(stderr, "rhaf-portal-cli: %s failed: %v. %s\n", command, err, hint)

	return exitFailure
}

func parseWriteFlags(flags *pflag.FlagSet, desired *rhaf.ForwardRequest, labels []string) error {
	for _, name := range []string{"discovery-binding", "invocation-binding"} {
		if flags.Changed(name) && strings.TrimSpace(flags.Lookup(name).Value.String()) == "" {
			return fmt.Errorf("--%s requires a binding name", name)
		}
	}
	if len(labels) > 0 {
		desired.Labels = make(map[string]string, len(labels))
	}
	for _, label := range labels {
		key, value, ok := strings.Cut(label, "=")
		if !ok || strings.TrimSpace(key) == "" {
			return errors.New("--label requires KEY=VALUE with a nonempty key")
		}
		desired.Labels[key] = value
	}

	return nil
}

func deleteForward(ctx context.Context, stdout io.Writer, client *rhaf.Client, name string) error {
	current, err := client.GetForDeletion(ctx, name)
	if err != nil {
		return err
	}
	if current == nil {
		return errForwardAbsent
	}
	absent := false
	completed, err := client.Delete(ctx, current, func() { absent = true })
	if err != nil {
		return err
	}
	if absent {
		return errForwardAbsent
	}
	result := "accepted, cleanup pending"
	if completed {
		result = "deleted"
	}
	_, err = fmt.Fprintf(stdout, "delete %q: %s\n", name, result)

	return err
}
