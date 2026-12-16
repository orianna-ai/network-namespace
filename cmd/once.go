package cmd

import (
	"errors"

	"github.com/spf13/pflag"
)

// onceValue is a flag's value that refuses to be set twice, so a repeated flag is an error rather
// than the last one winning.
type onceValue struct {
	// Value is the flag's own value, which onceValue sets.
	pflag.Value

	// set is whether the flag has been given.
	set bool
}

// Set sets the value to `s`, unless it has been set already.
func (v *onceValue) Set(s string) error {
	if v.set {
		return errors.New("given twice: give it once")
	}

	v.set = true

	return v.Value.Set(s)
}

// once makes each of `flags` that takes one value refuse to be given twice. A flag that takes a
// list adds to it each time it's given.
func once(flags *pflag.FlagSet) {
	flags.VisitAll(func(flag *pflag.Flag) {
		if _, list := flag.Value.(pflag.SliceValue); !list && flag.NoOptDefVal == "" {
			flag.Value = &onceValue{Value: flag.Value}
		}
	})
}
