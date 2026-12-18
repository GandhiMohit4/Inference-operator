# Kubernetes Inference Operator

A Kubernetes operator written in Go that manages the lifecycle of LLM inference endpoints through a declarative custom resource.

The goal of this project is to demonstrate how Kubernetes operators can automate the deployment and management of model-serving workloads, including model storage, model download, inference deployment, and endpoint readiness.

> **Project status:** Work in progress. The API and initial project scaffolding have been generated. Controller implementation, integration tests, and production-hardening features are being developed incrementally.

## Overview

Instead of manually creating a PersistentVolumeClaim, model-download Job, Deployment, and Service for every model, a user creates one `InferenceEndpoint` resource. The operator reconciles that resource into the Kubernetes objects required to serve the model.

### Core capabilities

- Declarative `InferenceEndpoint` custom resource.
- Persistent storage for downloaded model artifacts.
- Kubernetes Job to download a model from Hugging Face.
- vLLM Deployment to serve the model through an OpenAI-compatible API.
- Kubernetes Service to expose the inference endpoint inside the cluster.
- Status reporting for endpoint lifecycle and readiness.
- Optional NVIDIA GPU resource requests.
- Idempotent reconciliation of Kubernetes resources.

## Architecture

```mermaid
flowchart TD
    A[User applies InferenceEndpoint CR] --> B[Inference Operator]
    B --> C[Validate desired configuration]
    C --> D[Create PersistentVolumeClaim]
    D --> E[Create model download Job]
    E --> F{Download completed?}
    F -- No --> G[Update status: Downloading]
    G --> B
    F -- Yes --> H[Create vLLM Deployment]
    H --> I[Create Kubernetes Service]
    I --> J{Deployment ready?}
    J -- No --> K[Update status: Warming]
    K --> B
    J -- Yes --> L[Update status: Ready]
    L --> M[OpenAI-compatible inference endpoint]
```

## Technology Stack

| Component | Technology |
|---|---|
| Language | Go |
| Operator framework | Kubebuilder |
| Kubernetes SDK | controller-runtime |
| API | Custom Resource Definition (CRD) |
| Model serving | vLLM |
| Model source | Hugging Face |
| Workload orchestration | Kubernetes Jobs, Deployments, Services |
| Local development | Kind |
| Integration testing | envtest and Kind |
| Cloud validation | Amazon EKS with NVIDIA GPU nodes |

## Custom Resource Example

```yaml
apiVersion: inference.ai.platform.io/v1alpha1
kind: InferenceEndpoint
metadata:
  name: llama-endpoint
  namespace: default
spec:
  model: facebook/opt-125m
  replicas: 1
  storage:
    size: 10Gi
  gpu:
    enabled: false
    count: 0
    memoryUtilization: "0.8"
```

The schema may evolve as additional validation, model configuration, credentials, and runtime options are introduced.

## Reconciliation Workflow

The controller reconciles each `InferenceEndpoint` resource.

1. **Read the custom resource:** Retrieve the desired endpoint configuration.
2. **Validate the specification:** Check required fields and supported configuration.
3. **Create model storage:** Ensure the model PersistentVolumeClaim exists.
4. **Download the model:** Create a Kubernetes Job that downloads model files into the mounted volume.
5. **Check download status:** Wait for the Job to complete and report failures in the custom resource status.
6. **Deploy the inference server:** Create or reconcile a vLLM Deployment after model download succeeds.
7. **Expose the endpoint:** Create a Kubernetes Service for the inference Deployment.
8. **Report readiness:** Update the custom resource status when the Deployment becomes available.

The controller is designed to be idempotent. Repeated reconciliation should converge on the same desired state without creating duplicate resources.

## Endpoint Lifecycle

| Phase | Meaning |
|---|---|
| `Pending` | Resource has been accepted and is awaiting reconciliation. |
| `Downloading` | Model download Job is running. |
| `Warming` | Model download has completed and the inference Deployment is starting. |
| `Ready` | Inference Deployment is available and the Service has been created. |
| `Failed` | Validation or a dependent Kubernetes workload has failed. |

The status will also expose information such as the observed generation, endpoint URL, and Kubernetes conditions.

## Project Structure

The generated Kubebuilder layout can vary by version. The repository is expected to contain the following main areas:

```text
.
├── api/
│   └── v1alpha1/
│       └── inferenceendpoint_types.go
├── config/
│   ├── crd/
│   ├── rbac/
│   └── samples/
├── internal/
│   └── controller/
│       └── inferenceendpoint_controller.go
├── cmd/
│   └── main.go
├── Makefile
├── go.mod
└── README.md
```

Use the actual generated directory layout if it differs from this example.

## Prerequisites

- Go version compatible with the version specified in `go.mod`.
- Kubebuilder.
- Docker.
- kubectl.
- Kind for local Kubernetes development.
- Access to a Kubernetes cluster for integration testing.
- For GPU inference: NVIDIA GPU nodes, compatible NVIDIA drivers and container toolkit, and the NVIDIA Kubernetes device plugin or GPU Operator.

A GPU is not required to develop or unit-test the operator's reconciliation logic. GPU-backed inference should be validated on a suitable GPU-enabled cluster.

## Development

### 1. Initialize the Project

The project was initialized with:

```bash
kubebuilder init \
  --domain ai.platform.io \
  --repo ai.platform.io/inference-operator

kubebuilder create api \
  --group inference \
  --version v1alpha1 \
  --kind InferenceEndpoint
```

This produces the API group and version:

```text
inference.ai.platform.io/v1alpha1
```

### 2. Generate Code and Manifests

After changing API types or Kubebuilder markers, run:

```bash
make generate
make manifests
```

### 3. Resolve Go Dependencies and Build

```bash
go mod tidy
go build ./...
```

### 4. Create a Local Kind Cluster

```bash
kind create cluster --name inference-operator
kubectl cluster-info --context kind-inference-operator
```

### 5. Install the CRD

From the project root:

```bash
make install
```

### 6. Run the Controller Locally

```bash
make run
```

Keep the controller running in one terminal. In another terminal, apply a sample resource:

```bash
kubectl apply -f config/samples/
```

Inspect the custom resource and generated workloads:

```bash
kubectl get inferenceendpoints
kubectl describe inferenceendpoint llama-endpoint
kubectl get pvc,jobs,deployments,services
```

The sample filename and resource name should match the files generated in your repository.

## GPU Support

When GPU support is enabled, the inference Deployment should request the configured number of NVIDIA GPUs using the Kubernetes extended resource:

```yaml
resources:
  limits:
    nvidia.com/gpu: 1
```

GPU scheduling requires a compatible GPU node and a working NVIDIA device plugin. The operator expresses the workload's resource requirements; the Kubernetes scheduler and installed device plugin handle placement and allocation.

For local development on Kind without GPU hardware, test resource creation and reconciliation with GPU disabled. Validate actual GPU inference separately on an EKS cluster with compatible NVIDIA GPU nodes.

## Testing Strategy

### Unit Tests

Test pure logic and validation, including:

- Required model identifier validation.
- Replica and GPU configuration validation.
- Resource naming and label generation.
- Handling of invalid storage sizes and unsupported configurations.

Run:

```bash
go test ./...
```

### envtest

Use controller-runtime `envtest` to test reconciliation against a temporary Kubernetes API server and etcd.

Verify that the controller creates the expected resources and updates status correctly.

### Kind Integration Tests

Use a local Kind cluster to verify:

- CRD installation.
- Controller startup and watch behavior.
- PVC, Job, Deployment, and Service creation.
- Status transitions and recovery after dependent resources change.

### GPU Validation

Run an end-to-end inference test on a GPU-enabled cluster.

Confirm that:

- The Pod receives a GPU.
- The model loads successfully.
- The inference API responds successfully.

## Reliability and Design Considerations

The operator is being developed with the following principles:

- **Idempotent reconciliation:** Repeated reconciliations should not create duplicate resources.
- **Declarative management:** The custom resource is the source of desired state.
- **Status visibility:** Lifecycle transitions and failures should be visible through Kubernetes status and conditions.
- **Ownership:** Child resources should have owner references so Kubernetes garbage collection can clean them up when the custom resource is deleted.
- **Input validation:** Invalid configurations should be rejected or reported clearly.
- **Resource requests and limits:** Inference workloads should declare appropriate CPU, memory, and GPU requirements.
- **Secure credentials:** Hugging Face tokens should be supplied through Kubernetes Secrets, never embedded in the custom resource or container command.
- **Versioned configuration:** Model and runtime changes should be handled deliberately, including implications for cached model files and immutable Job Pod templates.

## Roadmap

- [x] Initialize the Kubebuilder project.
- [x] Generate the `InferenceEndpoint` API scaffold.
- [ ] Define and validate the complete custom resource specification.
- [ ] Implement the reconciliation controller.
- [ ] Create and manage the model PersistentVolumeClaim.
- [ ] Implement the model download Job and failure handling.
- [ ] Deploy and reconcile the vLLM workload.
- [ ] Create the inference Service and publish endpoint status.
- [ ] Add unit tests for validation and resource generation.
- [ ] Add envtest reconciliation tests.
- [ ] Add Kind-based integration tests.
- [ ] Add Hugging Face token support through Kubernetes Secrets.
- [ ] Add Prometheus metrics and operational dashboards.
- [ ] Add model upgrade and cache lifecycle handling.
- [ ] Validate GPU-backed inference on EKS.
- [ ] Add autoscaling and advanced scheduling support.

## Future Enhancements

Potential extensions include:

- Model cache reuse across inference endpoints.
- Token- and KV-cache-aware inference gateway integration.
- Autoscaling based on request queue depth, token throughput, and latency.
- Advanced GPU scheduling and resource profiles.
- Multi-model and multi-tenant support.
- Progressive rollout and rollback of model versions.
- Detailed metrics for time to first token (TTFT), inter-token latency, throughput, and GPU utilization.

## Author

**Mohit Gandhi**

GitHub: [GandhiMohit4](https://github.com/GandhiMohit4)

---

*This project is under active development. Features listed in the roadmap are planned and should not be interpreted as already implemented.*