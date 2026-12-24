package main

import (
	"context"
	"testing"
	"time"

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
