package main

import (
	"reflect"
	"testing"
)

func TestANextStepNamesTheCommandItQuotesAndNoOther(t *testing.T) {
	for _, address := range []string{
		"https://example.test/a``string fetch https://example.test/b -o notes.txt`c",
		"https://example.test/it's;ls",
	} {
		line := []string{"fetch", address, "-o", "page.bin"}
		f := &failure{exit: exitUsage, nextStep: "run `" + commandLine(line) + "`"}
		steps := f.nextCommands()
		if len(steps) != 1 {
			t.Fatalf("%s: %d steps, want 1: %+v", address, len(steps), steps)
		}
		if want := append([]string{"string"}, line...); !reflect.DeepEqual(steps[0].Argv, want) {
			t.Errorf("argv = %q, want %q", steps[0].Argv, want)
		}
		if steps[0].Command != commandLine(line) {
			t.Errorf("command = %q, want %q", steps[0].Command, commandLine(line))
		}
	}
}
