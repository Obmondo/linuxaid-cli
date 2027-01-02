package provisioner

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"gitea.obmondo.com/EnableIT/linuxaid-cli/internal/config"
	"gitea.obmondo.com/EnableIT/linuxaid-cli/internal/constant"
	"gitea.obmondo.com/EnableIT/linuxaid-cli/internal/puppet"
	"gitea.obmondo.com/EnableIT/linuxaid-cli/internal/shell"
	"gitea.obmondo.com/EnableIT/linuxaid-cli/internal/shell/shelltest"
	"gitea.obmondo.com/EnableIT/linuxaid-cli/internal/system"
)

const puppetCheckCmd = "puppet --version"

func setDistribution(t *testing.T, id string) {
	t.Helper()
	system.SetOSReleaseForTest(t, map[string]string{"ID": id})
}

func TestProvisionForTurrisInstallsOpenfactWithOpenvox(t *testing.T) {
	setDistribution(t, system.ConstDistributionNameTurrisOS)
	runner := &shelltest.Recorder{}
	service := puppet.NewService(nil, runner, config.Config{Opensource: true})

	if err := NewService(nil, service).ProvisionPuppet(); err != nil {
		t.Fatalf("ProvisionPuppet returned %v", err)
	}

	want := "gem install --no-document openfact:" + constant.OpenfactVersion + " openvox:" + constant.OpenvoxVersion
	if !slices.Contains(runner.Commands(), want) {
		t.Errorf("expected %q, got %v", want, runner.Commands())
	}
}

// TestOpenfactSeriesMatchesOpenvox fails when only one of the two versions moves to a new major.
func TestOpenfactSeriesMatchesOpenvox(t *testing.T) {
	openfactSeries := map[string]string{"8": "5", "9": "6"}

	openvoxMajor, _, _ := strings.Cut(constant.OpenvoxVersion, ".")
	openfactMajor, _, _ := strings.Cut(constant.OpenfactVersion, ".")

	if want := openfactSeries[openvoxMajor]; openfactMajor != want {
		t.Errorf("openvox %s needs openfact %q.x, got %s", constant.OpenvoxVersion, want, constant.OpenfactVersion)
	}
}

func TestRepairTurrisPuppet(t *testing.T) {
	broken := shell.Result{ExitCode: 1, Err: errors.New("exit status 1")}

	tests := []struct {
		name         string
		distribution string
		results      map[string]shell.Result
		want         []string
		wantErr      bool
	}{
		{
			name:         "leaves a working puppet alone",
			distribution: system.ConstDistributionNameTurrisOS,
			want:         []string{puppetCheckCmd},
		},
		{
			name:         "reinstalls a broken puppet",
			distribution: system.ConstDistributionNameTurrisOS,
			results:      map[string]shell.Result{puppetCheckCmd: broken},
			want:         append([]string{puppetCheckCmd}, turrisInstallCommands()...),
		},
		{
			name:         "stops at the first failing command",
			distribution: system.ConstDistributionNameTurrisOS,
			results:      map[string]shell.Result{puppetCheckCmd: broken, "opkg update": broken},
			want:         []string{puppetCheckCmd, "opkg update"},
			wantErr:      true,
		},
		{
			name:         "ignores other distributions",
			distribution: system.ConstDistributionNameUbuntu,
			results:      map[string]shell.Result{puppetCheckCmd: broken},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			setDistribution(t, test.distribution)
			runner := &shelltest.Recorder{Results: test.results}

			if err := RepairTurrisPuppet(runner); (err != nil) != test.wantErr {
				t.Fatalf("RepairTurrisPuppet returned %v, wantErr %v", err, test.wantErr)
			}

			if got := runner.Commands(); !slices.Equal(got, test.want) {
				t.Errorf("expected commands %v, got %v", test.want, got)
			}
		})
	}
}
