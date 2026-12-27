package sandbox

import (
	"slices"
	"strings"
	"testing"
)

func TestArgsAreLockedDown(t *testing.T) {
	s := &Spec{Image: "i", Script: "true", Limits: DefaultLimits, Mounts: []Mount{{Volume: "v", Path: "/v", ReadOnly: true}}}
	args, err := dockerArgs(s, "n")
	if err != nil {
		t.Fatal(err)
	}
	line := strings.Join(args, " ")
	for _, want := range []string{
		"--network none", "--cap-drop ALL", "--security-opt no-new-privileges", "--read-only", "--user 1000:1000",
		"--memory 5g", "--memory-swap 5g", "--cpus 2", "--pids-limit 2048", "type=volume,src=v,dst=/v,readonly",
	} {
		if !strings.Contains(line, want) {
			t.Errorf("missing %q in %s", want, line)
		}
	}
	for _, never := range []string{"--env", "-e", "--volume", "-v", "--privileged"} {
		if slices.Contains(args, never) {
			t.Errorf("unexpected %s", never)
		}
	}
	if strings.Contains(line, "type=bind") {
		t.Error("host path mounted")
	}
}

func TestHostPathsAreRefused(t *testing.T) {
	for _, v := range []string{"/etc", "", "../x", "a,type=bind"} {
		if _, err := dockerArgs(&Spec{Mounts: []Mount{{Volume: v, Path: "/x"}}}, "n"); err == nil {
			t.Errorf("%q was accepted", v)
		}
	}
}
