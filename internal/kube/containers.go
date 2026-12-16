package kube

import (
	"encoding/json"

	corev1 "k8s.io/api/core/v1"
)

// ContainerState is the state of one container of a pod, as drawn in lists.
type ContainerState int

const (
	ContainerStarting   ContainerState = iota // waiting to start, or running but not ready yet
	ContainerRunning                          // running and ready
	ContainerFailed                           // exited with an error, or cannot start
	ContainerTerminated                       // exited successfully
)

// containerStates returns the state of each container of p, in the order of
// its spec. Sidecars (init containers that keep running) come first; they
// count in kubectl's READY column too, other init containers do not.
func containerStates(p *corev1.Pod) []ContainerState {
	var out []ContainerState
	add := func(name string, statuses []corev1.ContainerStatus) {
		for _, s := range statuses {
			if s.Name == name {
				out = append(out, containerState(s))
				return
			}
		}
		// No status: the pod is not on a node yet, or was evicted from it.
		switch p.Status.Phase {
		case corev1.PodFailed:
			out = append(out, ContainerFailed)
		case corev1.PodSucceeded:
			out = append(out, ContainerTerminated)
		default:
			out = append(out, ContainerStarting)
		}
	}
	for _, c := range p.Spec.InitContainers {
		if c.RestartPolicy != nil && *c.RestartPolicy == corev1.ContainerRestartPolicyAlways {
			add(c.Name, p.Status.InitContainerStatuses)
		}
	}
	for _, c := range p.Spec.Containers {
		add(c.Name, p.Status.ContainerStatuses)
	}
	return out
}

func containerState(s corev1.ContainerStatus) ContainerState {
	switch {
	case s.State.Running != nil:
		if s.Ready {
			return ContainerRunning
		}
		return ContainerStarting
	case s.State.Terminated != nil:
		if s.State.Terminated.ExitCode == 0 {
			return ContainerTerminated
		}
		return ContainerFailed
	case s.State.Waiting != nil:
		switch s.State.Waiting.Reason {
		case "", "ContainerCreating", "PodInitializing":
			return ContainerStarting
		}
		return ContainerFailed // CrashLoopBackOff, ImagePullBackOff, ...
	}
	return ContainerStarting
}

// podContainerStates is containerStates of a pod in JSON, nil if it has no spec.
func podContainerStates(raw []byte) []ContainerState {
	var p corev1.Pod
	if json.Unmarshal(raw, &p) != nil {
		return nil
	}
	return containerStates(&p)
}
