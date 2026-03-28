// Copyright 2025 The OpenChoreo Authors
// SPDX-License-Identifier: Apache-2.0

package framework

import (
	"fmt"
	"strings"
	"time"

	"github.com/onsi/gomega"
)

const (
	DefaultTimeout = 3 * time.Minute
	DefaultPolling = 2 * time.Second
)

// PodStatus holds parsed pod information.
type PodStatus struct {
	Name     string
	Phase    string
	Restarts string
}

// GetPodStatuses returns the status of all non-completed pods in a namespace.
// Completed pods (Succeeded/Failed) are filtered out via field-selector so
// Job pods like the CA-extractor don't cause false failures.
func GetPodStatuses(kubeContext, namespace string) ([]PodStatus, error) {
	output, err := KubectlGet(kubeContext, namespace, "pods",
		"--field-selector=status.phase!=Succeeded,status.phase!=Failed",
		"-o", "custom-columns=NAME:.metadata.name,PHASE:.status.phase,RESTARTS:.status.containerStatuses[0].restartCount",
		"--no-headers")
	if err != nil {
		return nil, err
	}

	var pods []PodStatus
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		restarts := "<none>"
		if len(fields) >= 3 {
			restarts = fields[2]
		}
		pods = append(pods, PodStatus{
			Name:     fields[0],
			Phase:    fields[1],
			Restarts: restarts,
		})
	}
	return pods, nil
}

// AssertAllPodsRunning checks every non-completed pod in the namespace is Running.
// Designed for use inside Eventually(func(g Gomega) { ... }).
func AssertAllPodsRunning(g gomega.Gomega, kubeContext, namespace string) {
	pods, err := GetPodStatuses(kubeContext, namespace)
	g.Expect(err).NotTo(gomega.HaveOccurred(), "failed to get pods in %s", namespace)
	g.Expect(pods).NotTo(gomega.BeEmpty(), "no pods found in %s", namespace)

	for _, pod := range pods {
		g.Expect(pod.Phase).To(gomega.Equal("Running"),
			fmt.Sprintf("pod %s in %s is %s (restarts: %s)", pod.Name, namespace, pod.Phase, pod.Restarts))
	}
}

// GetDPNamespace discovers a data plane namespace by its controller labels.
// DP namespace names include a hash suffix and cannot be predicted, so we
// query by label selectors instead. OpenChoreo v1.0.0 renamed the namespace
// label from openchoreo.dev/controlplane-namespace to openchoreo.dev/namespace,
// so this helper supports both shapes.
func GetDPNamespace(kubeContext, cpNamespace, project, environment string) (string, error) {
	selectors := []string{
		fmt.Sprintf(
			"openchoreo.dev/namespace=%s,openchoreo.dev/project=%s,openchoreo.dev/environment=%s",
			cpNamespace, project, environment,
		),
		fmt.Sprintf(
			"openchoreo.dev/controlplane-namespace=%s,openchoreo.dev/project=%s,openchoreo.dev/environment=%s",
			cpNamespace, project, environment,
		),
	}

	var lastErr error
	for _, selector := range selectors {
		output, err := Kubectl(kubeContext,
			"get", "namespace",
			"-l", selector,
			"-o", "jsonpath={range .items[*]}{.metadata.name}{\"\\n\"}{end}",
		)
		if err != nil {
			lastErr = err
			continue
		}

		name := strings.TrimSpace(output)
		if name == "" {
			continue
		}

		return strings.Split(name, "\n")[0], nil
	}

	if lastErr != nil {
		return "", fmt.Errorf("failed to find dp namespace for cp=%s project=%s env=%s: %w", cpNamespace, project, environment, lastErr)
	}

	return "", fmt.Errorf("no dp namespace found for cp=%s project=%s env=%s", cpNamespace, project, environment)
}

// AssertResourceExists checks that a named resource exists in the namespace.
// Designed for use inside Eventually(func(g Gomega) { ... }).
func AssertResourceExists(g gomega.Gomega, kubeContext, namespace, resource, name string) {
	_, err := KubectlGetJsonpath(kubeContext, namespace, resource, name, "{.metadata.name}")
	g.Expect(err).NotTo(gomega.HaveOccurred(),
		fmt.Sprintf("%s/%s should exist in namespace %s", resource, name, namespace))
}

// AssertJsonpathEquals checks that a jsonpath value on a resource matches the expected string.
// Designed for use inside Eventually(func(g Gomega) { ... }).
func AssertJsonpathEquals(g gomega.Gomega, kubeContext, namespace, resource, name, jsonpath, expected string) {
	output, err := KubectlGetJsonpath(kubeContext, namespace, resource, name, jsonpath)
	g.Expect(err).NotTo(gomega.HaveOccurred(),
		fmt.Sprintf("failed to get %s on %s/%s in %s", jsonpath, resource, name, namespace))
	g.Expect(output).To(gomega.Equal(expected),
		fmt.Sprintf("%s/%s jsonpath %s: got %q, want %q", resource, name, jsonpath, output, expected))
}
