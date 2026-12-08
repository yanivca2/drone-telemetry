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
		if got := c.For(sock); !slices.Equal(got, want) {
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
