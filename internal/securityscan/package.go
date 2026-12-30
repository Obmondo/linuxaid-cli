package securityscan

import (
	"fmt"
	"slices"
	"strings"
)

const (
	kindDeb = "deb"
	kindRPM = "rpm"

	packagesURL = "https://packages.wazuh.com/production/5.x/"

	// AgentVersion is the version of the Wazuh agent the scan installs.
	AgentVersion = "5.0.0"
)

// Package is one build of the Wazuh agent. Its checksum is built in, so a changed file on the
// download server is refused.
type Package struct {
	kind   string
	url    string
	sha512 string
}

// packages holds the 5.0.0 agent by package kind and Go architecture. To move to another version,
// change the paths and take the checksums from packages.wazuh.com/production/5.x/checksums.
var packages = map[string]map[string]Package{ //nolint:gochecknoglobals
	kindDeb: {
		"amd64": {
			kind:   kindDeb,
			url:    packagesURL + "apt/pool/main/w/wazuh-agent/wazuh-agent_5.0.0_amd64.deb",
			sha512: "9f7b3fd1362716d474c49b469dbf30eede2989bd63449668a719a6a124d4718fb9303b0a21df7e5b9b4e96610b7a756fc7dbde71b64a6a695de2e205d74cb2c6",
		},
		"arm64": {
			kind:   kindDeb,
			url:    packagesURL + "apt/pool/main/w/wazuh-agent/wazuh-agent_5.0.0_arm64.deb",
			sha512: "f3ac97778d202bbfd75288fa5cd988d4858e61a96ab784649b1742f6b1ff1948e26591e4ecf954914435e11e686871bfcb9ad2d35d50f7a7b9d9fd744258fcc8",
		},
	},
	kindRPM: {
		"amd64": {
			kind:   kindRPM,
			url:    packagesURL + "yum/wazuh-agent-5.0.0.x86_64.rpm",
			sha512: "75b7cdee0136d044cf66081119de4b2088798342c4c366fe252834409424c4086258e7b46a7270741017706392f899a6e7e25891487c334f2a1f09ee7d6a18f4",
		},
		"arm64": {
			kind:   kindRPM,
			url:    packagesURL + "yum/wazuh-agent-5.0.0.aarch64.rpm",
			sha512: "73b5b636ad8cea6ee981f93654291823fd042401879bd2f115d20646920978437b3dca2c82902e2aa357fa61ec8fc5244949b1b8965dce41d8f6be74be7aec63",
		},
	},
}

// PackageFor returns the agent package for a distribution, given the ID and ID_LIKE of its os-release.
func PackageFor(osID, osIDLike, arch string) (Package, error) {
	family := append(strings.Fields(osIDLike), osID)
	kind := ""
	switch {
	case slices.Contains(family, "debian"), slices.Contains(family, "ubuntu"):
		kind = kindDeb
	case slices.Contains(family, "rhel"), slices.Contains(family, "ol"), slices.Contains(family, "suse"), slices.Contains(family, "sles"):
		kind = kindRPM
	}
	pkg, ok := packages[kind][arch]
	if !ok {
		return Package{}, fmt.Errorf("the security scan does not support %s on %s", osID, arch)
	}

	return pkg, nil
}
