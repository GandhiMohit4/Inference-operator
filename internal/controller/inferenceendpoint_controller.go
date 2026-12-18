/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controller

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	inferencev1alpha1 "ai.platform.io/inference-operator/api/v1alpha1"
)

const (
	modelVolumeName  = "model-storage"
	modelMountPath   = "/models"
	vllmImage        = "vllm/vllm-openai:v0.8.5"
	deploymentSuffix = "-inference"
	serviceSuffix    = "-inference"
)

// +kubebuilder:rbac:groups=inference.ai.platform.io,resources=inferenceendpoints,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=inference.ai.platform.io,resources=inferenceendpoints/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=inference.ai.platform.io,resources=inferenceendpoints/finalizers,verbs=update
// +kubebuilder:rbac:groups="",resources=persistentvolumeclaims;services;events,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=batch,resources=jobs,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=apps,resources=deployments,verbs=get;list;watch;create;update;patch;delete
type InferenceEndpointReconciler struct {
	client.Client
	Scheme   *runtime.Scheme
	Recorder record.EventRecorder
}

// +kubebuilder:rbac:groups=inference.ai.platform.io,resources=inferenceendpoints,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=inference.ai.platform.io,resources=inferenceendpoints/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=inference.ai.platform.io,resources=inferenceendpoints/finalizers,verbs=update

// Reconcile is part of the main kubernetes reconciliation loop which aims to
// move the current state of the cluster closer to the desired state.
// TODO(user): Modify the Reconcile function to compare the state specified by
// the InferenceEndpoint object against the actual cluster state, and then
// perform operations to make the cluster state reflect the state specified by
// the user.
//
// For more details, check Reconcile and its Result here:
// - https://pkg.go.dev/sigs.k8s.io/controller-runtime@v0.25.0/pkg/reconcile
func (r *InferenceEndpointReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := logf.FromContext(ctx)

	// Step 1: Fetch the custom resource.
	endpoint := &inferencev1alpha1.InferenceEndpoint{}
	err := r.Get(ctx, req.NamespacedName, endpoint)
	if err != nil {
		if errors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}

	//Validate the endpoint
	err = ValidateEndpoint(endpoint)
	if err != nil {
		return r.SetPhase(ctx, endpoint, "Failed", err.Error())
	}

	// Ensure model storage.
	err = r.EnsurePVC(ctx, endpoint)
	if err != nil {
		return r.SetPhase(ctx, endpoint, "Failed", err.Error())
	}
	// Ensure Download Job

	err = r.EnsureDownloadJob(ctx, endpoint)
	if err != nil {
		return r.SetPhase(ctx, endpoint, "Failed", err.Error())
	}

	// Check job status
	completed, failed, reason := r.DownloadJobStatus(ctx, endpoint)

	if failed {
		return r.SetPhase(ctx, endpoint, "Failed", reason)
	}

	if !completed {
		return r.SetPhase(ctx, endpoint, "Downloading", "Waiting for model download")
	}
	// Ensure deployment
	err = r.EnsureDeployment(ctx, endpoint)
	if err != nil {
		return r.SetPhase(ctx, endpoint, "Failed", err.Error())
	}

	// Ensure Service
	err = r.EnsureService(ctx, endpoint)
	if err != nil {
		return r.SetPhase(ctx, endpoint, "Failed", err.Error())
	}

	// Check Deplyment readiness
	ready, err := r.DeploymentReady(ctx, endpoint)
	if err != nil {
		return ctrl.Result{}, err
	}

	if !ready {
		return r.SetPhase(ctx, endpoint, "Warming", "Waiting for inference server readiness")
	}

	logger.Info("Inference endpoint is ready", "name", endpoint.Name)

	return r.SetPhase(ctx, endpoint, "Ready", "Inference endpoint is healthy")
}

// SetupWithManager sets up the controller with the Manager.
func (r *InferenceEndpointReconciler) SetupWithManager(mgr ctrl.Manager) error {
	r.Client = mgr.GetClient()
	r.Scheme = mgr.GetScheme()
	r.Recorder = mgr.GetEventRecorderFor("inferenceendpoint-controller")

	return ctrl.NewControllerManagedBy(mgr).
		For(&inferencev1alpha1.InferenceEndpoint{}).
		Owns(&corev1.PersistentVolumeClaim{}).
		Owns(&batchv1.Job{}).
		Owns(&appsv1.Deployment{}).
		Owns(&corev1.Service{}).
		Complete(r)
}

// Helper Functions

func endpointLabels(handle *inferencev1alpha1.InferenceEndpoint) map[string]string {
	return map[string]string{
		"app.kubernetes.io/name":      "inference-endpoint",
		"app.kubernetes.io/instance":  handle.Name,
		"app.kubernetes.io/component": "inference-server",
	}
}

func ValidateEndpoint(handle *inferencev1alpha1.InferenceEndpoint) error {
	if strings.TrimSpace(handle.Spec.Model) == "" {
		return fmt.Errorf("Spec model cannot be empty")
	}

	if handle.Spec.Replicas < 0 {
		return fmt.Errorf("Replicas cannot be less than ZERO")
	}

	if handle.Spec.Storage.Size == "" {
		return fmt.Errorf("Storage Size cannot be empty")
	}

	quantity, err := resource.ParseQuantity(handle.Spec.Storage.Size)
	if err != nil || quantity.Sign() <= 0 {
		return fmt.Errorf("Invalid Storage Size: %q", handle.Spec.Storage.Size)
	}

	if handle.Spec.GPU.Enabled && handle.Spec.GPU.Count < 1 {
		return fmt.Errorf("GPU is enabled and GPU count is less than 1")
	}

	if !handle.Spec.GPU.Enabled && handle.Spec.GPU.Count > 0 {
		return fmt.Errorf("GPU is disabled and GPU count is more than 0")
	}

	if handle.Spec.GPU.MemoryUtilization != "" {
		val, err := strconv.ParseFloat(handle.Spec.GPU.MemoryUtilization, 64)
		if err != nil {
			return fmt.Errorf("spec.gpu.memoryUtilization must be a valid number string: %w", err)
		}
		if val < 0.1 || val > 0.99 {
			return fmt.Errorf("spec.gpu.memoryUtilization must be between 0.1 and 0.99, got %s", handle.Spec.GPU.MemoryUtilization)
		}
	}
	return nil
}

func (r *InferenceEndpointReconciler) EnsurePVC(ctx context.Context, handle *inferencev1alpha1.InferenceEndpoint) error {
	name := handle.Name + "-model"
	existing := &corev1.PersistentVolumeClaim{}

	err := r.Get(ctx, types.NamespacedName{
		Name:      name,
		Namespace: handle.Namespace,
	}, existing)

	if err == nil {
		// This first version treats storage size as immutable.
		// Resize support can be added separately.
		requested, err := resource.ParseQuantity(handle.Spec.Storage.Size)
		if err != nil {
			return err
		}

		current := existing.Spec.Resources.Requests[corev1.ResourceStorage]
		if requested.Cmp(current) != 0 {
			return fmt.Errorf(
				"PVC %s already exists with size %s; requested size is %s",
				name, current.String(), requested.String(),
			)
		}

		return nil
	}

	if !errors.IsNotFound(err) {
		return err
	}

	quantity, err := resource.ParseQuantity(handle.Spec.Storage.Size)
	if err != nil {
		return err
	}

	pvc := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: handle.Namespace,
		},
		Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes: []corev1.PersistentVolumeAccessMode{
				corev1.ReadWriteOnce,
			},
			Resources: corev1.VolumeResourceRequirements{
				Requests: corev1.ResourceList{
					corev1.ResourceStorage: quantity,
				},
			},
		},
	}

	if handle.Spec.Storage.StorageClassName != "" {
		pvc.Spec.StorageClassName = &handle.Spec.Storage.StorageClassName
	}

	if err := controllerutil.SetControllerReference(
		handle, pvc, r.Scheme,
	); err != nil {
		return err
	}

	if err := r.Create(ctx, pvc); err != nil {
		return err
	}

	if r.Recorder != nil {
		r.Recorder.Event(handle, corev1.EventTypeNormal, "PVCCreated",
			"Created model storage PVC")
	}

	return nil
}

func (r *InferenceEndpointReconciler) EnsureDownloadJob(ctx context.Context, handle *inferencev1alpha1.InferenceEndpoint) error {
	name := "inference-endpoint-job"
	existing := &batchv1.Job{}

	err := r.Get(ctx, types.NamespacedName{
		Name:      name,
		Namespace: handle.Namespace,
	}, existing)
	if err == nil {
		return nil
	}

	if !errors.IsNotFound(err) {
		return err
	}
	backoffLimit := int32(3)
	//modelHash := fmt.Sprintf("%x", sha256.Sum256([]byte(handle.Spec.Model)))
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: handle.Namespace,
			Labels: map[string]string{
				"app.kubernetes.io/name":      "inference-endpoint",
				"app.kubernetes.io/instance":  handle.Name,
				"app.kubernetes.io/component": "model-download",
				//"inference.ai.platform.io/model-hash": modelHash,
			},
		},
		Spec: batchv1.JobSpec{
			BackoffLimit: &backoffLimit,
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					RestartPolicy: corev1.RestartPolicyNever,
					Containers: []corev1.Container{
						{
							Name:  "model-downloader",
							Image: "python:3.12-slim",
							Command: []string{
								"sh", "-c",
								`pip install --no-cache-dir huggingface_hub &&
python -c 'import os; from huggingface_hub import snapshot_download; snapshot_download(repo_id=os.environ["MODEL_ID"], local_dir="/models/model")'`,
							},
							Env: []corev1.EnvVar{
								{
									Name:  "MODEL_ID",
									Value: handle.Spec.Model,
								},
							},
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      modelVolumeName,
									MountPath: modelMountPath,
								},
							},
							Resources: corev1.ResourceRequirements{
								Requests: corev1.ResourceList{
									corev1.ResourceCPU:    resource.MustParse("250m"),
									corev1.ResourceMemory: resource.MustParse("512Mi"),
								},
								Limits: corev1.ResourceList{
									corev1.ResourceCPU:    resource.MustParse("1"),
									corev1.ResourceMemory: resource.MustParse("2Gi"),
								},
							},
						},
					},
					Volumes: []corev1.Volume{
						{
							Name: modelVolumeName,
							VolumeSource: corev1.VolumeSource{
								PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
									ClaimName: handle.Name + "-model",
								},
							},
						},
					},
				},
			},
		},
	}

	if err := controllerutil.SetControllerReference(
		handle, job, r.Scheme,
	); err != nil {
		return err
	}

	if err := r.Create(ctx, job); err != nil {
		return err
	}

	if r.Recorder != nil {
		r.Recorder.Event(handle, corev1.EventTypeNormal, "DownloadStarted",
			"Started model download Job")
	}

	return nil
}

func (r *InferenceEndpointReconciler) EnsureService(ctx context.Context, handle *inferencev1alpha1.InferenceEndpoint) error {
	name := handle.Name + serviceSuffix

	service := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: handle.Namespace,
		},
	}

	_, err := controllerutil.CreateOrUpdate(
		ctx, r.Client, service,
		func() error {
			if err := controllerutil.SetControllerReference(
				handle, service, r.Scheme,
			); err != nil {
				return err
			}

			service.Labels = endpointLabels(handle)
			service.Spec.Type = corev1.ServiceTypeClusterIP
			service.Spec.Selector = endpointLabels(handle)

			service.Spec.Ports = []corev1.ServicePort{
				{
					Name:       "http",
					Port:       8000,
					TargetPort: intstr.FromInt(8000),
					Protocol:   corev1.ProtocolTCP,
				},
			}

			return nil
		},
	)

	return err
}

func (r *InferenceEndpointReconciler) EnsureDeployment(ctx context.Context, handle *inferencev1alpha1.InferenceEndpoint) error {
	name := handle.Name + deploymentSuffix
	replicas := handle.Spec.Replicas

	if replicas < 1 {
		replicas = 1
	}

	labels := endpointLabels(handle)

	gpuEnabled := handle.Spec.GPU.Enabled
	gpuCount := handle.Spec.GPU.Count

	memoryUtilization := handle.Spec.GPU.MemoryUtilization
	if memoryUtilization == "" {
		memoryUtilization = "0.8"
	}

	requests := corev1.ResourceList{
		corev1.ResourceCPU:    resource.MustParse("500m"),
		corev1.ResourceMemory: resource.MustParse("1Gi"),
	}

	limits := corev1.ResourceList{
		corev1.ResourceCPU:    resource.MustParse("2"),
		corev1.ResourceMemory: resource.MustParse("2Gi"),
	}

	if gpuEnabled {
		gpuQuantity := resource.MustParse(fmt.Sprintf("%d", gpuCount))
		requests[corev1.ResourceName("nvidia.com/gpu")] = gpuQuantity
		limits[corev1.ResourceName("nvidia.com/gpu")] = gpuQuantity
	}

	deployment := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: handle.Namespace,
		},
	}

	_, err := controllerutil.CreateOrUpdate(
		ctx, r.Client, deployment,
		func() error {
			if err := controllerutil.SetControllerReference(
				handle, deployment, r.Scheme,
			); err != nil {
				return err
			}

			deployment.Labels = labels

			deployment.Spec.Replicas = &replicas

			deployment.Spec.Selector = &metav1.LabelSelector{
				MatchLabels: labels,
			}

			deployment.Spec.Template.ObjectMeta.Labels = labels

			deployment.Spec.Template.Spec = corev1.PodSpec{
				Containers: []corev1.Container{
					{
						Name:            "vllm",
						Image:           vllmImage,
						ImagePullPolicy: corev1.PullIfNotPresent,
						Command:         []string{"vllm", "serve"},
						Args: []string{
							"/models/model",
							"--host", "0.0.0.0",
							"--port", "8000",
							"--gpu-memory-utilization",
							fmt.Sprintf("%s", memoryUtilization),
						},
						Ports: []corev1.ContainerPort{
							{
								Name:          "http",
								ContainerPort: 8000,
								Protocol:      corev1.ProtocolTCP,
							},
						},
						Resources: corev1.ResourceRequirements{
							Requests: requests,
							Limits:   limits,
						},
						VolumeMounts: []corev1.VolumeMount{
							{
								Name:      modelVolumeName,
								MountPath: modelMountPath,
							},
						},
						StartupProbe: &corev1.Probe{
							ProbeHandler: corev1.ProbeHandler{
								HTTPGet: &corev1.HTTPGetAction{
									Path: "/health",
									Port: intstr.FromInt(8000),
								},
							},
							PeriodSeconds:    10,
							FailureThreshold: 60,
						},
						ReadinessProbe: &corev1.Probe{
							ProbeHandler: corev1.ProbeHandler{
								HTTPGet: &corev1.HTTPGetAction{
									Path: "/health",
									Port: intstr.FromInt(8000),
								},
							},
							PeriodSeconds: 10,
						},
					},
				},
				Volumes: []corev1.Volume{
					{
						Name: modelVolumeName,
						VolumeSource: corev1.VolumeSource{
							PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
								ClaimName: handle.Name + "-model",
							},
						},
					},
				},
			}

			return nil
		},
	)

	return err
}

func (r *InferenceEndpointReconciler) DownloadJobStatus(ctx context.Context, handle *inferencev1alpha1.InferenceEndpoint) (bool, bool, string) {
	job := &batchv1.Job{}

	err := r.Get(ctx, types.NamespacedName{
		Name:      "inference-endpoint-job",
		Namespace: handle.Namespace,
	}, job)

	if err != nil {
		return false, false, ""
	}

	for _, condition := range job.Status.Conditions {
		if condition.Type == batchv1.JobComplete &&
			condition.Status == corev1.ConditionTrue {
			return true, false, "Model download completed"
		}

		if condition.Type == batchv1.JobFailed &&
			condition.Status == corev1.ConditionTrue {
			return false, true, condition.Message
		}
	}

	return false, false, "Model download is running"
}

func (r *InferenceEndpointReconciler) DeploymentReady(ctx context.Context, handle *inferencev1alpha1.InferenceEndpoint) (bool, error) {
	deployment := &appsv1.Deployment{}

	err := r.Get(ctx, types.NamespacedName{
		Name:      handle.Name + deploymentSuffix,
		Namespace: handle.Namespace,
	}, deployment)

	if err != nil {
		if errors.IsNotFound(err) {
			return false, nil
		}
		return false, err
	}

	replicas := handle.Spec.Replicas
	if replicas < 1 {
		replicas = 1
	}

	if deployment.Status.ObservedGeneration < deployment.Generation {
		return false, nil
	}

	if deployment.Status.UpdatedReplicas < replicas {
		return false, nil
	}

	if deployment.Status.AvailableReplicas < replicas {
		return false, nil
	}

	return true, nil
}

func (r *InferenceEndpointReconciler) SetPhase(ctx context.Context, handle *inferencev1alpha1.InferenceEndpoint, phase string, message string) (ctrl.Result, error) {
	base := handle.DeepCopy()

	handle.Status.Phase = phase
	handle.Status.ObservedGeneration = handle.Generation

	conditionStatus := metav1.ConditionFalse
	if phase == "Ready" {
		conditionStatus = metav1.ConditionTrue
	}

	meta.SetStatusCondition(
		&handle.Status.Conditions,
		metav1.Condition{
			Type:               "Ready",
			Status:             conditionStatus,
			Reason:             phase,
			Message:            message,
			ObservedGeneration: handle.Generation,
		},
	)

	if phase == "Ready" {
		handle.Status.URL = fmt.Sprintf(
			"http://%s.%s.svc.cluster.local:8000",
			handle.Name+serviceSuffix,
			handle.Namespace,
		)
	} else {
		handle.Status.URL = ""
	}

	if err := r.Status().Patch(
		ctx, handle, client.MergeFrom(base),
	); err != nil {
		return ctrl.Result{}, err
	}

	if phase == "Ready" {
		return ctrl.Result{}, nil
	}

	// Poll while the download or inference server is progressing.
	return ctrl.Result{
		RequeueAfter: 10 * time.Second,
	}, nil
}
