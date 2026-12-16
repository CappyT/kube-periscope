package kube

import (
	"slices"
	"testing"
)

func TestPodContainers(t *testing.T) {
	const spec = `"spec":{"initContainers":[{"name":"setup"},{"name":"proxy","restartPolicy":"Always"}],"containers":[{"name":"app"},{"name":"log"}]}`
	for _, c := range []struct {
		name, raw string
		want      []ContainerState
	}{
		{"spec order, sidecar first, init container left out", `{` + spec + `,"status":{"phase":"Running",
			"initContainerStatuses":[{"name":"setup","state":{"terminated":{"exitCode":0}}},{"name":"proxy","ready":true,"state":{"running":{}}}],
			"containerStatuses":[{"name":"log","state":{"terminated":{"exitCode":0}}},{"name":"app","state":{"waiting":{"reason":"CrashLoopBackOff"}}}]}}`,
			[]ContainerState{ContainerRunning, ContainerFailed, ContainerTerminated}},
		{"not ready, exit code", `{"spec":{"containers":[{"name":"a"},{"name":"b"},{"name":"c"}]},"status":{"containerStatuses":[
			{"name":"a","ready":false,"state":{"running":{}}},{"name":"b","state":{"terminated":{"exitCode":137}}},
			{"name":"c","state":{"waiting":{"reason":"ContainerCreating"}}}]}}`,
			[]ContainerState{ContainerStarting, ContainerFailed, ContainerStarting}},
		{"not scheduled", `{"spec":{"containers":[{"name":"a"}]},"status":{"phase":"Pending"}}`, []ContainerState{ContainerStarting}},
		{"evicted", `{"spec":{"containers":[{"name":"a"}]},"status":{"phase":"Failed","reason":"Evicted"}}`, []ContainerState{ContainerFailed}},
		{"metadata only", `{"metadata":{"name":"a"}}`, nil},
	} {
		if got := podContainerStates([]byte(c.raw)); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

func TestParsePodTable(t *testing.T) {
	raw := []byte(`{"kind":"Table","columnDefinitions":[{"name":"Name"},{"name":"Ready"}],"rows":[{"cells":["web-1","1/1"],
	"object":{"kind":"Pod","metadata":{"name":"web-1","namespace":"default"},"spec":{"containers":[{"name":"a"}]},
	"status":{"containerStatuses":[{"name":"a","ready":true,"state":{"running":{}}}]}}}]}`)
	tb, err := parseTable(raw, true)
	if err != nil {
		t.Fatal(err)
	}
	if r := tb.Rows[0]; r.Key() != "default/web-1" || !slices.Equal(r.Containers, []ContainerState{ContainerRunning}) {
		t.Errorf("unexpected row: %+v", r)
	}
}
