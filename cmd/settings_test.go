package cmd

import (
	"slices"
	"testing"
)

func TestSetTakesNegativeValues(t *testing.T) {
	c := setCmd()
	if err := c.ParseFlags([]string{"--switch", "ch1.position", "-65", "trig.level", "-20"}); err != nil {
		t.Fatalf("a negative value was read as a flag: %v", err)
	}
	if got, want := c.Flags().Args(), []string{"ch1.position", "-65", "trig.level", "-20"}; !slices.Equal(got, want) {
		t.Fatalf("args %q, want %q", got, want)
	}
	if on, _ := c.Flags().GetBool("switch"); !on {
		t.Fatal("--switch before the settings must still be a flag")
	}
}
