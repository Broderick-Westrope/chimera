package main

import (
	"slices"
	"testing"

	"github.com/Broderick-Westrope/chimera/internal/mutation"
)

func TestOperatorFlags(t *testing.T) {
	defaults := mutation.DefaultOperators()
	without := func(ops []mutation.Operator, drop ...mutation.Operator) []mutation.Operator {
		return slices.DeleteFunc(slices.Clone(ops), func(op mutation.Operator) bool { return slices.Contains(drop, op) })
	}
	tests := map[string]struct {
		args []string
		want []mutation.Operator
	}{
		"none":                 {args: nil, want: defaults},
		"disable":              {args: []string{"--disable", "INVERT_LOGICAL"}, want: without(defaults, mutation.InvertLogical)},
		"extended":             {args: []string{"--extended"}, want: mutation.AllOperators()},
		"extended and disable": {args: []string{"--extended", "--disable", "zero-body"}, want: without(mutation.AllOperators(), mutation.ZeroBody)},
		"one Go operator":      {args: []string{"--operators", "NIL_ERROR"}, want: []mutation.Operator{mutation.NilError}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			var opts options
			fs := newFlags(&opts)
			if err := fs.Parse(tc.args); err != nil {
				t.Fatal(err)
			}
			cfg, err := opts.config(nil)
			if err != nil {
				t.Fatal(err)
			}
			var got []mutation.Operator
			for _, op := range mutation.AllOperators() {
				if cfg.Operators == nil && slices.Contains(defaults, op) || cfg.Operators[op] {
					got = append(got, op)
				}
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
}
