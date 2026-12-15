// Copyright 2026 The RHAF Portal Operator Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/rhaf-ai/rhaf-portal-operator/internal/rhaf"
)

func availability(value *bool) string {
	if value == nil {
		return "-"
	}

	return strconv.FormatBool(*value)
}

func printForward(stdout io.Writer, forward *rhaf.Forward, verbose bool) error {
	_, err := fmt.Fprintf(stdout, "Name: %q\nState: %s\nAddress: %q\nNamespace base: %q\n",
		forward.Name, forward.State, forward.Address, forward.NamespaceBase)
	if err != nil || !verbose {
		return err
	}

	labels := make([]string, 0, len(forward.Labels))
	for _, key := range slices.Sorted(maps.Keys(forward.Labels)) {
		labels = append(labels, fmt.Sprintf("%q=%q", key, forward.Labels[key]))
	}
	_, err = fmt.Fprintf(stdout, "Registration ID: %q\nConventional namespace: %q\nProgressive namespace: %q\n"+
		"Labels: %s\nCredential bindings: discovery=%q invocation=%q\nAvailable: %s\nMessage: %q\n",
		forward.RegistrationID, forward.ConventionalNamespace, forward.ProgressiveNamespace,
		strings.Join(labels, " "), forward.CredentialBindings.Discovery, forward.CredentialBindings.Invocation,
		availability(forward.Available), forward.Message)

	return err
}

func catalog(ctx context.Context, stdout io.Writer, client *rhaf.Client) error {
	result, err := client.Catalog(ctx)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(stdout, "Status: %s\nMessage: %q\n", result.Status, result.Message); err != nil {
		return err
	}
	for _, product := range result.Products {
		if _, err := fmt.Fprintf(stdout, "Product: %q %q\n", product.ID, product.DisplayName); err != nil {
			return err
		}
		for _, link := range product.Links {
			if _, err := fmt.Fprintf(stdout, "  %q: %q\n", link.Label, link.URL); err != nil {
				return err
			}
		}
	}

	return nil
}

func quotedField(value string) string {
	if value == "" {
		return "-"
	}

	return strconv.Quote(value)
}

type listRow struct {
	name, state, details string
}

func list(ctx context.Context, stdout io.Writer, client *rhaf.Client, verbose bool) error {
	header := "NAME\tSTATE"
	var rows []listRow
	if verbose {
		forwards, err := client.ListVerbose(ctx)
		if err != nil {
			return err
		}
		header += "\tADDRESS\tNAMESPACE BASE\tAVAILABLE\tREGISTRATION ID"
		for i := range forwards {
			f := &forwards[i]
			rows = append(rows, listRow{name: f.Name, state: f.State, details: fmt.Sprintf("\t%s\t%s\t%s\t%s", quotedField(f.Address), quotedField(f.NamespaceBase), availability(f.Available), quotedField(f.RegistrationID))})
		}
	} else {
		summaries, err := client.List(ctx)
		if err != nil {
			return err
		}
		for _, f := range summaries {
			rows = append(rows, listRow{name: f.Name, state: f.State})
		}
	}
	if len(rows) == 0 {
		_, err := fmt.Fprintln(stdout, "No forwards.")

		return err
	}
	slices.SortFunc(rows, func(a, b listRow) int { return strings.Compare(a.name, b.name) })
	const columnPadding = 2
	table := tabwriter.NewWriter(stdout, 0, 0, columnPadding, ' ', 0)
	_, _ = fmt.Fprintln(table, header)
	for _, row := range rows {
		if _, err := fmt.Fprintf(table, "%q\t%s%s\n", row.name, row.state, row.details); err != nil {
			return err
		}
	}

	return table.Flush()
}
