package cluster

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	mcv1 "github.com/openshift/api/machineconfiguration/v1"
	"github.com/rh-ecosystem-edge/eco-goinfra/pkg/clients"
	"github.com/rh-ecosystem-edge/eco-goinfra/pkg/mco"
	"github.com/rh-ecosystem-edge/eco-goinfra/pkg/nodes"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/klog/v2"
)

// IgnitionForFile builds an Ignition config that overwrites filePath with body using mode 0644.
func IgnitionForFile(filePath, body string) []byte {
	klog.V(90).Infof("Rendering ignition config for %s", filePath)

	jsonPath, _ := json.Marshal(filePath) // Marshaling a string always succeeds.
	encoded := "data:text/plain;charset=utf-8;base64," + base64.StdEncoding.EncodeToString([]byte(body))

	return []byte(fmt.Sprintf(
		`{"ignition":{"version":"3.5.0"},"storage":{"files":[`+
			`{"path":%s,"mode":%d,"overwrite":true,"contents":{"source":%q}}]}}`,
		jsonPath, 0o644, encoded))
}

// PickWorkerFromPool returns the name of a schedulable worker managed by the target pool.
func PickWorkerFromPool(apiClient *clients.Settings, poolName string) (string, error) {
	pool, err := mco.NewMCPBuilder(apiClient, poolName).Get()
	if err != nil {
		return "", err
	}

	if pool.Spec.Paused {
		return "", fmt.Errorf("MachineConfigPool %s is paused", pool.Name)
	}

	selector, err := metav1.LabelSelectorAsSelector(pool.Spec.NodeSelector)
	if err != nil {
		return "", err
	}

	if pool.Spec.NodeSelector == nil || selector.Empty() {
		return "", fmt.Errorf("pool %s has no node selector", pool.Name)
	}

	members, err := nodes.List(apiClient, metav1.ListOptions{LabelSelector: selector.String()})
	if err != nil {
		return "", err
	}

	var names []string

	for _, member := range members {
		if member.Object.Spec.Unschedulable {
			continue
		}

		annotations := member.Object.Annotations
		onCurrentConfig := pool.Status.Configuration.Name != "" &&
			annotations["machineconfiguration.openshift.io/currentConfig"] == pool.Status.Configuration.Name
		onDesiredConfig := pool.Spec.Configuration.Name != "" &&
			annotations["machineconfiguration.openshift.io/desiredConfig"] == pool.Spec.Configuration.Name

		if onCurrentConfig || onDesiredConfig {
			names = append(names, member.Object.Name)
		}
	}

	if len(names) == 0 {
		return "", fmt.Errorf("no schedulable worker managed by pool %s", pool.Name)
	}

	slices.Sort(names)

	return names[0], nil
}

// WaitForPoolRollout waits until the pool reports the specified MachineConfig as applied.
func WaitForPoolRollout(
	ctx context.Context, apiClient *clients.Settings, poolName, machineConfigName string, timeout time.Duration) error {
	pool := mco.NewMCPBuilder(apiClient, poolName)
	if pool == nil {
		return fmt.Errorf("failed to initialize MachineConfigPool %s", poolName)
	}

	return pollUntilSuccess(ctx, timeout, func() error {
		current, err := pool.Get()
		if err != nil {
			return err
		}

		updated := slices.ContainsFunc(current.Status.Conditions, func(condition mcv1.MachineConfigPoolCondition) bool {
			return condition.Type == mcv1.MachineConfigPoolUpdated && condition.Status == corev1.ConditionTrue
		})
		includesConfig := slices.ContainsFunc(current.Status.Configuration.Source, func(source corev1.ObjectReference) bool {
			return source.Name == machineConfigName
		})

		if !updated || !includesConfig {
			return fmt.Errorf("pool %s has not finished applying %s", current.Name, machineConfigName)
		}

		return nil
	})
}
