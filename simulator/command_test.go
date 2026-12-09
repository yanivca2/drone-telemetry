package simulator

import (
	"slices"
	"strings"
	"testing"
)

func TestGeneratorCommandPutsEachDronesSocketInPlace(t *testing.T) {
	c, err := ParseGeneratorCommand("  nice -n 5   mygen --out={socket} --log /var/log/{socket}.log -v ")
	if err != nil {
		t.Fatal(err)
	}
	for _, sock := range []string{"/tmp/kernel/drn-0001.sock", "/tmp/kernel/drn-0002.sock"} {
		want := []string{"nice", "-n", "5", "mygen", "--out=" + sock, "--log", "/var/log/" + sock + ".log", "-v"}
		if got := c.For(sock, 5); !slices.Equal(got, want) {
			t.Errorf("For(%s) = %q, want %q", sock, got, want)
		}
	}
	if c[4] != "--out={socket}" {
		t.Fatal("For changed the template")
	}
}

func TestGeneratorCommandNeedsAProgramAndTheSocket(t *testing.T) {
	for template, want := range map[string]string{
		"":                  "empty",
		"   ":               "empty",
		"mockgen":           "no {socket} placeholder",
		"mockgen /tmp/sock": "no {socket} placeholder",
		"mockgen {Socket}":  "no {socket} placeholder",
	} {
		if _, err := ParseGeneratorCommand(template); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want an error saying %q", template, err, want)
		}
	}
}

func TestGeneratorCommandPutsTheRateInPlace(t *testing.T) {
	c, err := ParseGeneratorCommand("mockgen --rate {rate} --x={rate}/s {socket}")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"mockgen", "--rate", "2.5", "--x=2.5/s", "/s.sock"}
	if got := c.For("/s.sock", 2.5); !slices.Equal(got, want) {
		t.Fatalf("For = %q, want %q", got, want)
	}
}

func TestParseKernelLogRate(t *testing.T) {
	for in, want := range map[string]float64{"5/s": 5, "5": 5, "0.01/s": 0.01, "1000": 1000, "2.5/s": 2.5} {
		if got, err := ParseKernelLogRate(in); err != nil || got != want {
			t.Errorf("ParseKernelLogRate(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, in := range []string{"", "/s", "0", "0.001/s", "1001/s", "5/m", "five", "NaN", "Inf/s", "-5/s"} {
		if _, err := ParseKernelLogRate(in); err == nil {
			t.Errorf("ParseKernelLogRate(%q) succeeded", in)
		}
	}
}
