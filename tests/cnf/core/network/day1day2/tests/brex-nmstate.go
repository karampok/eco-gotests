package tests

import (
	"context"
	"path"
	"strings"
	"text/template"

	cniutils "github.com/containernetworking/cni/pkg/utils"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/rh-ecosystem-edge/eco-goinfra/pkg/mco"
	"github.com/rh-ecosystem-edge/eco-goinfra/pkg/reportxml"
	. "github.com/rh-ecosystem-edge/eco-gotests/tests/cnf/core/network/internal/netinittools"
	"github.com/rh-ecosystem-edge/eco-gotests/tests/cnf/core/network/internal/netparam"
	"github.com/rh-ecosystem-edge/eco-gotests/tests/internal/cluster"
)

var _ = Describe("br-ex nmstate migration", Serial, Label("brex-nmstate"), func() {
	It("migrates br-ex from configure-ovs to nmstate on one worker", reportxml.ID("90774"), func(ctx SpecContext) {
		poolName := NetConfig.CnfMcpLabel

		nodeName, err := cluster.PickWorkerFromPool(APIClient, poolName)
		Expect(err).NotTo(HaveOccurred(), "Failed to select a worker for migration")
		Expect(isNodeUsingNMStateBrEx(nodeName)).To(BeFalse(), "%s already uses NMState for br-ex", nodeName)

		uplinkInterface, err := cluster.ExecCmdOnNodeHost(APIClient, nodeName,
			"nmcli --escape no -g connection.interface-name connection show ovs-if-phys0")
		Expect(err).NotTo(HaveOccurred())

		uplinkInterface = strings.TrimSpace(uplinkInterface)
		Expect(cniutils.ValidateInterfaceName(uplinkInterface)).To(Succeed(),
			"Invalid br-ex uplink %q on %s", uplinkInterface, nodeName)

		var policy strings.Builder
		Expect(nmstateTemplate.Execute(&policy, uplinkInterface)).To(Succeed(),
			"Failed to render the NMState policy for %s", nodeName)

		nmstatePath := path.Join("/etc/nmstate/openshift", strings.Split(nodeName, ".")[0]+".yml")
		mc := mco.NewMCBuilder(APIClient, "99-brex-nmstate").
			WithLabel("machineconfiguration.openshift.io/role", poolName).
			WithRawConfig(cluster.IgnitionForFile(nmstatePath, policy.String()))

		Expect(APIClient.Client.Create(ctx, mc.Definition)).To(Succeed(), "Failed to create %s", mc.Definition.Name)
		err = cluster.WaitForPoolRollout(ctx, APIClient, poolName, mc.Definition.Name, netparam.MCOWaitTimeout)
		Expect(err).NotTo(HaveOccurred())
		Expect(cluster.RebootWorker(ctx, APIClient, nodeName, netparam.MCOWaitTimeout)).To(Succeed(),
			"Failed to reboot %s", nodeName)

		Expect(isNodeUsingNMStateBrEx(nodeName)).To(BeTrue(),
			"Expected a persistent active br-ex-if profile and configure-ovs to report a skip on %s", nodeName)

		smokeTestCluster(ctx, nodeName)
	})
})

//nolint:godox // The TODOs document the pending smoke checks.
func smokeTestCluster(ctx context.Context, nodeName string) {
	// TODO: Check that all cluster nodes are Ready.
	// TODO: Check pod scheduling on the migrated node and connectivity for all traffic types.
}

func isNodeUsingNMStateBrEx(nodeName string) (bool, error) {
	profiles, err := cluster.ExecCmdOnNodeHost(APIClient, nodeName,
		"nmcli --colors no -t -f NAME,DEVICE,FILENAME con show --active")
	if err != nil {
		return false, err
	}

	for line := range strings.Lines(profiles) {
		if strings.HasPrefix(line, "br-ex-if:br-ex:/etc/NetworkManager/system-connections/") {
			journal, err := cluster.ExecCmdOnNodeHost(APIClient, nodeName,
				"journalctl -u ovs-configuration.service -b --no-pager")
			if err != nil {
				return false, err
			}

			return strings.Contains(journal, "Skipping configure-ovs due to manual network configuration"), nil
		}
	}

	return false, nil
}

// Go fills in the uplink name. NMState evaluates the capture expressions on the worker.
const nmstateTemplateText = `capture:
  base-iface: interfaces.name=={{ printf "%q" . }}
  new-iface: capture.base-iface | interfaces.ipv4.forwarding:=null
  base-iface-routes: routes.running.next-hop-interface=={{ printf "%q" . }}
  bridge-routes: capture.base-iface-routes | routes.running.next-hop-interface:="br-ex"
desired:
  routes:
    config: "{{ "{{ capture.bridge-routes.routes.running }}" }}"
  interfaces:
  - name: br-ex
    type: ovs-interface
    state: up
    mac-address: "{{ "{{ capture.new-iface.interfaces.0.mac-address }}" }}"
    ipv4: "{{ "{{ capture.new-iface.interfaces.0.ipv4 }}" }}"
    ipv6: "{{ "{{ capture.new-iface.interfaces.0.ipv6 }}" }}"
    mtu: "{{ "{{ capture.new-iface.interfaces.0.mtu }}" }}"
  - name: br-ex
    type: ovs-bridge
    state: up
    bridge:
      options:
        mcast-snooping-enable: false
      port:
      - name: {{ printf "%q" . }}
      - name: br-ex
`

var nmstateTemplate = template.Must(template.New("nmstate").Parse(nmstateTemplateText))
