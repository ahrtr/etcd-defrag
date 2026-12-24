package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"
	"go.etcd.io/etcd/api/v3/etcdserverpb"
	clientv3 "go.etcd.io/etcd/client/v3"

	"github.com/ahrtr/etcd-defrag/internal/config"
)

type fakeMoveLeaderClient struct {
	fakeHealthCheckClient
	transferees []uint64
}

func (f *fakeMoveLeaderClient) MoveLeader(_ context.Context, id uint64) (*clientv3.MoveLeaderResponse, error) {
	f.transferees = append(f.transferees, id)
	return &clientv3.MoveLeaderResponse{}, nil
}

func TestMoveLeaderIgnoresLearners(t *testing.T) {
	oldCreateClient := createClient
	t.Cleanup(func() {
		createClient = oldCreateClient
	})

	testCases := []struct {
		name                string
		members             []*etcdserverpb.Member
		expectedTransferees []uint64
	}{
		{
			name:                "learner is listed before the follower",
			members:             []*etcdserverpb.Member{{ID: 1, IsLearner: true}, {ID: 2}, {ID: 3}},
			expectedTransferees: []uint64{3},
		},
		{
			name:    "leader is the only voting member",
			members: []*etcdserverpb.Member{{ID: 1, IsLearner: true}, {ID: 2}},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			fakeClient := &fakeMoveLeaderClient{fakeHealthCheckClient: fakeHealthCheckClient{
				memberListResp: &clientv3.MemberListResponse{Members: tc.members},
			}}
			createClient = func(*clientv3.ConfigSpec) (EtcdCluster, error) {
				return fakeClient, nil
			}

			cfg := config.GlobalConfig{Endpoints: []string{"127.0.0.1:2379"}, CommandTimeout: time.Second}
			require.NoError(t, moveLeader(cfg, 2, "127.0.0.1:2379"))
			require.Equal(t, tc.expectedTransferees, fakeClient.transferees)
		})
	}
}

// fakeLeaderClient is the client of a healthy leader that can't hand over the
// leadership.
type fakeLeaderClient struct {
	fakeHealthCheckClient
}

func (f *fakeLeaderClient) Get(context.Context, string, ...clientv3.OpOption) (*clientv3.GetResponse, error) {
	return &clientv3.GetResponse{}, nil
}

func (f *fakeLeaderClient) AlarmList(context.Context) (*clientv3.AlarmResponse, error) {
	return &clientv3.AlarmResponse{}, nil
}

func (f *fakeLeaderClient) Status(context.Context, string) (*clientv3.StatusResponse, error) {
	return &clientv3.StatusResponse{
		Header: &etcdserverpb.ResponseHeader{MemberId: 1},
		Leader: 1,
	}, nil
}

func (f *fakeLeaderClient) MoveLeader(context.Context, uint64) (*clientv3.MoveLeaderResponse, error) {
	return nil, errors.New("etcdserver: request timed out, leader transfer took too long")
}

// TestLeaderMoveFailureExitCode runs the command in a subprocess, because it
// exits the process on failure.
func TestLeaderMoveFailureExitCode(t *testing.T) {
	if os.Getenv("TEST_LEADER_MOVE_FAILURE") == "" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestLeaderMoveFailureExitCode$")
		cmd.Env = append(os.Environ(), "TEST_LEADER_MOVE_FAILURE=1")
		out, err := cmd.CombinedOutput()

		var exitErr *exec.ExitError
		require.ErrorAs(t, err, &exitErr, string(out))
		require.Equal(t, 1, exitErr.ExitCode(), string(out))
		require.Contains(t, string(out), "1 (total 1) endpoint(s) failed to be defragmented.")
		require.NotContains(t, string(out), "The defragmentation is successful.")
		return
	}

	createClient = func(*clientv3.ConfigSpec) (EtcdCluster, error) {
		return &fakeLeaderClient{fakeHealthCheckClient{
			memberListResp: &clientv3.MemberListResponse{
				Members: []*etcdserverpb.Member{{ID: 1}, {ID: 2}},
			},
		}}, nil
	}

	globalCfg = config.GlobalConfig{
		Endpoints:             []string{"127.0.0.1:2379"},
		CommandTimeout:        time.Second,
		ContinueOnError:       true,
		MoveLeader:            true,
		EtcdStorageQuotaBytes: 1,
	}
	defragCommandFunc(&cobra.Command{}, nil)
}
