// Copyright 2026 The OpenChoreo Authors
// SPDX-License-Identifier: Apache-2.0

package e2e

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/yaml"

	openchoreov1alpha1 "github.com/openchoreo/openchoreo/api/v1alpha1"
)

const (
	clusterDataPlane   = "e2e-shared"
	openChoreoAPIVer   = "openchoreo.dev/v1alpha1"
	kubernetesAPIVerV1 = "v1"
)

var connRunID = fmt.Sprintf("%d", time.Now().UnixNano())

var cpNs = fmt.Sprintf("e2e-conn-%s", connRunID)
var cpNs2 = fmt.Sprintf("e2e-conn2-%s", connRunID)

func mustRawExtension(value any) *runtime.RawExtension {
	data, err := json.Marshal(value)
	if err != nil {
		panic(fmt.Sprintf("failed to marshal raw extension: %v", err))
	}
	return &runtime.RawExtension{Raw: data}
}

func mustYAMLDocs(objects ...any) string {
	docs := make([]string, 0, len(objects))
	for _, obj := range objects {
		data, err := yaml.Marshal(obj)
		if err != nil {
			panic(fmt.Sprintf("failed to marshal yaml document: %v", err))
		}
		docs = append(docs, strings.TrimSpace(string(data)))
	}
	return strings.Join(docs, "\n---\n")
}

func cpNamespaceYAML() string {
	ns := &corev1.Namespace{
		TypeMeta: metav1.TypeMeta{APIVersion: kubernetesAPIVerV1, Kind: "Namespace"},
		ObjectMeta: metav1.ObjectMeta{
			Name: cpNs,
			Labels: map[string]string{
				"openchoreo.dev/controlplane-namespace": "true",
			},
		},
	}
	return mustYAMLDocs(ns)
}

func platformResourcesYAML(cpNamespace string, environments, projects []string) string {
	promotionPaths := make([]map[string]any, 0)
	promotionPath := func(source string, target string) map[string]any {
		return map[string]any{
			"sourceEnvironmentRef": map[string]any{
				"name": source,
			},
			"targetEnvironmentRefs": []map[string]any{{
				"name": target,
			}},
		}
	}

	if len(environments) == 0 {
		promotionPaths = append(promotionPaths, promotionPath("development", "development"))
	} else if len(environments) == 1 {
		promotionPaths = append(promotionPaths, promotionPath(environments[0], environments[0]))
	} else {
		for i := 0; i < len(environments)-1; i++ {
			promotionPaths = append(promotionPaths, promotionPath(environments[i], environments[i+1]))
		}
	}

	docs := []any{
		map[string]any{
			"apiVersion": openChoreoAPIVer,
			"kind":       "DeploymentPipeline",
			"metadata": map[string]any{
				"name":      "default",
				"namespace": cpNamespace,
				"labels": map[string]string{
					"openchoreo.dev/name": "default",
				},
			},
			"spec": map[string]any{
				"promotionPaths": promotionPaths,
			},
		},
	}

	for _, env := range environments {
		docs = append(docs, &openchoreov1alpha1.Environment{
			TypeMeta: metav1.TypeMeta{APIVersion: openChoreoAPIVer, Kind: "Environment"},
			ObjectMeta: metav1.ObjectMeta{
				Name:      env,
				Namespace: cpNamespace,
				Labels: map[string]string{
					"openchoreo.dev/name": env,
				},
			},
			Spec: openchoreov1alpha1.EnvironmentSpec{
				DataPlaneRef: &openchoreov1alpha1.DataPlaneRef{
					Kind: openchoreov1alpha1.DataPlaneRefKindClusterDataPlane,
					Name: clusterDataPlane,
				},
				IsProduction: false,
			},
		})
	}

	for _, proj := range projects {
		docs = append(docs, map[string]any{
			"apiVersion": openChoreoAPIVer,
			"kind":       "Project",
			"metadata": map[string]any{
				"name":      proj,
				"namespace": cpNamespace,
				"labels": map[string]string{
					"openchoreo.dev/name": proj,
				},
			},
			"spec": map[string]any{
				"deploymentPipelineRef": map[string]any{
					"name": "default",
				},
			},
		})
	}

	return mustYAMLDocs(docs...)
}

// componentTypeYAML returns a ComponentType that renders Deployment + Service + HTTPRoute (internal)
// and injects resolved dependency env vars into the rendered Deployment.
func componentTypeYAML(cpNamespace string) string {
	deploymentTemplate := map[string]any{
		"apiVersion": "apps/v1",
		"kind":       "Deployment",
		"metadata": map[string]any{
			"name":      "${metadata.name}",
			"namespace": "${metadata.namespace}",
			"labels":    "${metadata.labels}",
		},
		"spec": map[string]any{
			"replicas": 1,
			"selector": map[string]any{
				"matchLabels": "${metadata.podSelectors}",
			},
			"template": map[string]any{
				"metadata": map[string]any{
					"labels": "${metadata.podSelectors}",
				},
				"spec": map[string]any{
					"containers": []any{map[string]any{
						"name":  "main",
						"image": "${workload.container.image}",
						"args":  "${has(workload.container.args) ? workload.container.args : oc_omit()}",
						"env":   "${size(dependencies.envVars) > 0 ? dependencies.envVars : oc_omit()}",
					}},
				},
			},
		},
	}

	serviceTemplate := map[string]any{
		"apiVersion": "v1",
		"kind":       "Service",
		"metadata": map[string]any{
			"name":      "${metadata.componentName}",
			"namespace": "${metadata.namespace}",
			"labels":    "${metadata.labels}",
		},
		"spec": map[string]any{
			"type":     "ClusterIP",
			"selector": "${metadata.podSelectors}",
			"ports":    "${workload.toServicePorts()}",
		},
	}

	// HTTPRoute for internal visibility endpoints.
	// Uses forEach to generate one HTTPRoute per endpoint that declares internal visibility.
	httpRouteInternalTemplate := map[string]any{
		"apiVersion": "gateway.networking.k8s.io/v1",
		"kind":       "HTTPRoute",
		"metadata": map[string]any{
			"name":      `${oc_generate_name(metadata.componentName, endpoint, "internal")}`,
			"namespace": "${metadata.namespace}",
			"labels":    `${oc_merge(metadata.labels, {"openchoreo.dev/endpoint-name": endpoint, "openchoreo.dev/endpoint-visibility": "internal"})}`,
		},
		"spec": map[string]any{
			"parentRefs": []any{map[string]any{
				"name":      "${gateway.ingress.internal.name}",
				"namespace": "${gateway.ingress.internal.namespace}",
			}},
			"hostnames": `${[gateway.ingress.internal.?http, gateway.ingress.internal.?https].filter(g, g.hasValue()).map(g, g.value().host).distinct().map(h, metadata.environmentName + "-" + metadata.componentNamespace + "." + h)}`,
			"rules": []any{map[string]any{
				"matches": []any{map[string]any{
					"path": map[string]any{
						"type":  "PathPrefix",
						"value": "/${metadata.componentName}-${endpoint}",
					},
				}},
				"filters": []any{map[string]any{
					"type": "URLRewrite",
					"urlRewrite": map[string]any{
						"path": map[string]any{
							"type":               "ReplacePrefixMatch",
							"replacePrefixMatch": "/",
						},
					},
				}},
				"backendRefs": []any{map[string]any{
					"name": "${metadata.componentName}",
					"port": "${workload.endpoints[endpoint].port}",
				}},
			}},
		},
	}

	ct := map[string]any{
		"apiVersion": openChoreoAPIVer,
		"kind":       "ComponentType",
		"metadata": map[string]any{
			"name":      "e2e-conn-service",
			"namespace": cpNamespace,
		},
		"spec": map[string]any{
			"workloadType": "deployment",
			"validations": []any{map[string]any{
				"rule":    "${size(workload.endpoints) > 0}",
				"message": "e2e-conn-service must have at least one endpoint.",
			}},
			"resources": []any{
				map[string]any{"id": "deployment", "template": deploymentTemplate},
				map[string]any{
					"id":          "service",
					"includeWhen": "${size(workload.endpoints) > 0}",
					"template":    serviceTemplate,
				},
				map[string]any{
					"id":       "httproute-internal",
					"forEach":  `${workload.endpoints.transformList(name, ep, ("internal" in ep.visibility && ep.type in ["HTTP", "REST", "GraphQL", "Websocket"]) ? [name] : []).flatten()}`,
					"var":      "endpoint",
					"template": httpRouteInternalTemplate,
				},
			},
		},
	}

	return mustYAMLDocs(ct)
}

type endpointDef struct {
	epType     string
	port       int
	visibility []string
}

type connectionDef struct {
	namespace          string
	project            string
	component          string
	endpoint           string
	visibility         string
	environmentMapping map[string]string
	envURL             string
	envHost            string
	envPort            string
}

func buildWorkloadEndpoints(endpoints map[string]endpointDef) map[string]any {
	if len(endpoints) == 0 {
		return nil
	}

	result := make(map[string]any, len(endpoints))
	for epName, ep := range endpoints {
		endpoint := map[string]any{
			"type": ep.epType,
			"port": ep.port,
		}
		if len(ep.visibility) > 0 {
			endpoint["visibility"] = ep.visibility
		}
		result[epName] = endpoint
	}
	return result
}

func buildWorkloadDependencies(connections []connectionDef) map[string]any {
	if len(connections) == 0 {
		return nil
	}

	endpoints := make([]any, 0, len(connections))
	for _, conn := range connections {
		dependency := map[string]any{
			"component":   conn.component,
			"name":        conn.endpoint,
			"visibility":  conn.visibility,
			"envBindings": map[string]any{},
		}
		if conn.project != "" {
			dependency["project"] = conn.project
		}

		envBindings := dependency["envBindings"].(map[string]any)
		if conn.envURL != "" {
			envBindings["address"] = conn.envURL
		}
		if conn.envHost != "" {
			envBindings["host"] = conn.envHost
		}
		if conn.envPort != "" {
			envBindings["port"] = conn.envPort
		}

		endpoints = append(endpoints, dependency)
	}

	return map[string]any{
		"endpoints": endpoints,
	}
}

// componentWithConnectionsYAML returns a Component + Workload pair, with optional connections.
func componentWithConnectionsYAML(
	cpNamespace, project, name, componentType, image string,
	args []string,
	endpoints map[string]endpointDef,
	connections []connectionDef,
) string {
	comp := &openchoreov1alpha1.Component{
		TypeMeta: metav1.TypeMeta{APIVersion: openChoreoAPIVer, Kind: "Component"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: cpNamespace,
			Labels: map[string]string{
				"openchoreo.dev/name": name,
			},
		},
		Spec: openchoreov1alpha1.ComponentSpec{
			Owner: openchoreov1alpha1.ComponentOwner{ProjectName: project},
			ComponentType: openchoreov1alpha1.ComponentTypeRef{
				Name: componentType,
			},
			AutoDeploy: true,
		},
	}

	workloadSpec := map[string]any{
		"owner": map[string]any{
			"projectName":   project,
			"componentName": name,
		},
		"container": map[string]any{
			"image": image,
			"args":  args,
		},
	}
	if builtEndpoints := buildWorkloadEndpoints(endpoints); builtEndpoints != nil {
		workloadSpec["endpoints"] = builtEndpoints
	}
	if builtDependencies := buildWorkloadDependencies(connections); builtDependencies != nil {
		workloadSpec["dependencies"] = builtDependencies
	}

	workload := map[string]any{
		"apiVersion": openChoreoAPIVer,
		"kind":       "Workload",
		"metadata": map[string]any{
			"name":      name,
			"namespace": cpNamespace,
			"labels": map[string]string{
				"openchoreo.dev/name": name,
			},
		},
		"spec": workloadSpec,
	}

	return mustYAMLDocs(comp, workload)
}

// workloadOnlyYAML returns only a Workload resource (for updating an existing component's workload).
func workloadOnlyYAML(
	cpNamespace, project, name, image string,
	args []string,
	endpoints map[string]endpointDef,
	connections []connectionDef,
) string {
	workloadSpec := map[string]any{
		"owner": map[string]any{
			"projectName":   project,
			"componentName": name,
		},
		"container": map[string]any{
			"image": image,
			"args":  args,
		},
	}
	if builtEndpoints := buildWorkloadEndpoints(endpoints); builtEndpoints != nil {
		workloadSpec["endpoints"] = builtEndpoints
	}
	if builtDependencies := buildWorkloadDependencies(connections); builtDependencies != nil {
		workloadSpec["dependencies"] = builtDependencies
	}

	workload := map[string]any{
		"apiVersion": openChoreoAPIVer,
		"kind":       "Workload",
		"metadata": map[string]any{
			"name":      name,
			"namespace": cpNamespace,
			"labels": map[string]string{
				"openchoreo.dev/name": name,
			},
		},
		"spec": workloadSpec,
	}

	return mustYAMLDocs(workload)
}
