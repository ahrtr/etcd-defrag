package main

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"go.etcd.io/etcd/api/v3/etcdserverpb"
	clientv3 "go.etcd.io/etcd/client/v3"

	"github.com/ahrtr/etcd-defrag/internal/config"
)

func TestEndpointsForHealthCheck_SkipHealthcheckClusterEndpoints(t *testing.T) {
	oldCreateClient := createClient
	t.Cleanup(func() {
		createClient = oldCreateClient
	})

	testCases := []struct {
		name                            string
		skipHealthcheckClusterEndpoints bool
		endpoints                       []string
		memberListResponse              *clientv3.MemberListResponse
		expectedEndpoints               []string
	}{
		{
			name:                            "flag disabled returns cluster endpoints",
			skipHealthcheckClusterEndpoints: false,
			endpoints:                       []string{"192.168.1.10:2379"},
			memberListResponse: &clientv3.MemberListResponse{
				Members: []*etcdserverpb.Member{
					{ClientURLs: []string{"192.168.1.10:2379"}},
					{ClientURLs: []string{"192.168.1.11:2379"}},
					{ClientURLs: []string{"192.168.1.12:2379"}},
				},
			},
			expectedEndpoints: []string{"192.168.1.10:2379", "192.168.1.11:2379", "192.168.1.12:2379"},
		},
		{
			name:                            "flag enabled returns provided endpoints only",
			skipHealthcheckClusterEndpoints: true,
			endpoints:                       []string{"192.168.1.10:2379"},
			memberListResponse: &clientv3.MemberListResponse{
				Members: []*etcdserverpb.Member{
					{ClientURLs: []string{"192.168.1.10:2379"}},
					{ClientURLs: []string{"192.168.1.11:2379"}},
					{ClientURLs: []string{"192.168.1.12:2379"}},
				},
			},
			expectedEndpoints: []string{"192.168.1.10:2379"},
		},
		{
			name:                            "flag enabled with multiple endpoints",
			skipHealthcheckClusterEndpoints: true,
			endpoints:                       []string{"192.168.1.10:2379", "192.168.1.11:2379"},
			memberListResponse: &clientv3.MemberListResponse{
				Members: []*etcdserverpb.Member{
					{ClientURLs: []string{"192.168.1.10:2379"}},
					{ClientURLs: []string{"192.168.1.11:2379"}},
					{ClientURLs: []string{"192.168.1.12:2379"}},
				},
			},
			expectedEndpoints: []string{"192.168.1.10:2379", "192.168.1.11:2379"},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			fakeClient := &fakeHealthCheckClient{
				memberListResp: tc.memberListResponse,
			}

			createClient = func(cfgSpec *clientv3.ConfigSpec) (EtcdCluster, error) {
				return fakeClient, nil
			}

			cfg := config.GlobalConfig{
				SkipHealthcheckClusterEndpoints: tc.skipHealthcheckClusterEndpoints,
				Endpoints:                       tc.endpoints,
			}

			var actualEndpoints []string
			var err error

			if cfg.SkipHealthcheckClusterEndpoints {
				actualEndpoints, err = endpointsFromCmd(cfg)
			} else {
				actualEndpoints, err = endpointsFromCluster(cfg)
			}

			require.NoError(t, err)
			require.ElementsMatch(t, tc.expectedEndpoints, actualEndpoints)
		})
	}
}

func TestEndpointsFromCluster_ExcludesLearners(t *testing.T) {
	oldCreateClient := createClient
	t.Cleanup(func() {
		createClient = oldCreateClient
	})

	testCases := []struct {
		name               string
		memberListResponse *clientv3.MemberListResponse
		expectedEndpoints  []string
	}{
		{
			name: "includes only voting members",
			memberListResponse: &clientv3.MemberListResponse{
				Members: []*etcdserverpb.Member{
					{ClientURLs: []string{"192.168.1.10:2379"}, IsLearner: false},
					{ClientURLs: []string{"192.168.1.11:2379"}, IsLearner: true},
					{ClientURLs: []string{"192.168.1.12:2379"}, IsLearner: false},
				},
			},
			expectedEndpoints: []string{"192.168.1.10:2379", "192.168.1.12:2379"},
		},
		{
			name: "all learners excluded",
			memberListResponse: &clientv3.MemberListResponse{
				Members: []*etcdserverpb.Member{
					{ClientURLs: []string{"192.168.1.10:2379"}, IsLearner: true},
					{ClientURLs: []string{"192.168.1.11:2379"}, IsLearner: true},
				},
			},
			expectedEndpoints: []string{},
		},
		{
			name: "all voting members included",
			memberListResponse: &clientv3.MemberListResponse{
				Members: []*etcdserverpb.Member{
					{ClientURLs: []string{"192.168.1.10:2379"}, IsLearner: false},
					{ClientURLs: []string{"192.168.1.11:2379"}, IsLearner: false},
				},
			},
			expectedEndpoints: []string{"192.168.1.10:2379", "192.168.1.11:2379"},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			fakeClient := &fakeHealthCheckClient{
				memberListResp: tc.memberListResponse,
			}

			createClient = func(cfgSpec *clientv3.ConfigSpec) (EtcdCluster, error) {
				return fakeClient, nil
			}

			cfg := config.GlobalConfig{
				Endpoints: []string{"192.168.1.10:2379"},
			}

			actualEndpoints, err := endpointsFromCluster(cfg)
			require.NoError(t, err)
			require.ElementsMatch(t, tc.expectedEndpoints, actualEndpoints)
		})
	}
}

func TestCheckAllMembersDBSize(t *testing.T) {
	testCases := []struct {
		name        string
		gcfg        config.GlobalConfig
		statusList  []epStatus
		expectedEps []string
	}{
		{
			name: "all members below threshold",
			gcfg: config.GlobalConfig{
				EtcdStorageQuotaBytes: 1000,
				DisalarmThreshold:     0.8,
			},
			statusList: []epStatus{
				{Ep: "ep1", Resp: &clientv3.StatusResponse{DbSize: 700}},
				{Ep: "ep2", Resp: &clientv3.StatusResponse{DbSize: 600}},
				{Ep: "ep3", Resp: &clientv3.StatusResponse{DbSize: 500}},
			},
			expectedEps: nil,
		},
		{
			name: "some members above threshold",
			gcfg: config.GlobalConfig{
				EtcdStorageQuotaBytes: 1000,
				DisalarmThreshold:     0.8,
			},
			statusList: []epStatus{
				{Ep: "ep1", Resp: &clientv3.StatusResponse{DbSize: 900}},
				{Ep: "ep2", Resp: &clientv3.StatusResponse{DbSize: 850}},
				{Ep: "ep3", Resp: &clientv3.StatusResponse{DbSize: 500}},
			},
			expectedEps: []string{"ep1", "ep2"},
		},
		{
			name: "all members above threshold",
			gcfg: config.GlobalConfig{
				EtcdStorageQuotaBytes: 1000,
				DisalarmThreshold:     0.5,
			},
			statusList: []epStatus{
				{Ep: "ep1", Resp: &clientv3.StatusResponse{DbSize: 600}},
				{Ep: "ep2", Resp: &clientv3.StatusResponse{DbSize: 700}},
				{Ep: "ep3", Resp: &clientv3.StatusResponse{DbSize: 800}},
			},
			expectedEps: []string{"ep1", "ep2", "ep3"},
		},
		{
			name: "empty status list",
			gcfg: config.GlobalConfig{
				EtcdStorageQuotaBytes: 1000,
				DisalarmThreshold:     0.8,
			},
			statusList:  []epStatus{},
			expectedEps: nil,
		},
		{
			name: "zero threshold",
			gcfg: config.GlobalConfig{
				EtcdStorageQuotaBytes: 1000,
				DisalarmThreshold:     0.0,
			},
			statusList: []epStatus{
				{Ep: "ep1", Resp: &clientv3.StatusResponse{DbSize: 100}},
				{Ep: "ep2", Resp: &clientv3.StatusResponse{DbSize: 50}},
			},
			expectedEps: []string{"ep1", "ep2"},
		},
		{
			name: "threshold at boundary",
			gcfg: config.GlobalConfig{
				EtcdStorageQuotaBytes: 1000,
				DisalarmThreshold:     0.8,
			},
			statusList: []epStatus{
				{Ep: "ep1", Resp: &clientv3.StatusResponse{DbSize: 800}}, // exactly at threshold
				{Ep: "ep2", Resp: &clientv3.StatusResponse{DbSize: 801}}, // just above threshold
			},
			expectedEps: []string{"ep2"},
		},
		{
			name: "quota reported by the members takes precedence over the flag",
			gcfg: config.GlobalConfig{
				EtcdStorageQuotaBytes: 1000,
				DisalarmThreshold:     0.8,
			},
			statusList: []epStatus{
				{Ep: "ep1", Resp: &clientv3.StatusResponse{DbSize: 900, DbSizeQuota: 2000}},  // below 2000*0.8
				{Ep: "ep2", Resp: &clientv3.StatusResponse{DbSize: 1700, DbSizeQuota: 2000}}, // above 2000*0.8
				{Ep: "ep3", Resp: &clientv3.StatusResponse{DbSize: 700, DbSizeQuota: 500}},   // above 500*0.8
			},
			expectedEps: []string{"ep2", "ep3"},
		},
		{
			name: "members with and without a reported quota",
			gcfg: config.GlobalConfig{
				EtcdStorageQuotaBytes: 1000,
				DisalarmThreshold:     0.8,
			},
			statusList: []epStatus{
				{Ep: "ep1", Resp: &clientv3.StatusResponse{DbSize: 900}},                    // above 1000*0.8
				{Ep: "ep2", Resp: &clientv3.StatusResponse{DbSize: 900, DbSizeQuota: 2000}}, // below 2000*0.8
			},
			expectedEps: []string{"ep1"},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			eps := checkAllMembersDBSize(tc.gcfg, tc.statusList)

			require.ElementsMatch(t, tc.expectedEps, eps, "unexpected endpoints above threshold")
		})
	}
}

func TestStorageQuotaBytes(t *testing.T) {
	gcfg := config.GlobalConfig{EtcdStorageQuotaBytes: 2 * 1024 * 1024 * 1024}

	testCases := []struct {
		name          string
		status        epStatus
		expectedQuota int64
	}{
		{
			name:          "quota reported by the member (etcd v3.6+)",
			status:        epStatus{Ep: "ep1", Resp: &clientv3.StatusResponse{DbSizeQuota: 8 * 1024 * 1024 * 1024}},
			expectedQuota: 8 * 1024 * 1024 * 1024,
		},
		{
			name:          "quota not reported (etcd v3.5)",
			status:        epStatus{Ep: "ep1", Resp: &clientv3.StatusResponse{}},
			expectedQuota: 2 * 1024 * 1024 * 1024,
		},
		{
			name:          "quota disabled on the member",
			status:        epStatus{Ep: "ep1", Resp: &clientv3.StatusResponse{DbSizeQuota: -1}},
			expectedQuota: 2 * 1024 * 1024 * 1024,
		},
		{
			name:          "no status response",
			status:        epStatus{Ep: "ep1"},
			expectedQuota: 2 * 1024 * 1024 * 1024,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.expectedQuota, tc.status.storageQuotaBytes(gcfg))
		})
	}
}

type fakeHealthCheckClient struct {
	*clientv3.Client
	memberListResp *clientv3.MemberListResponse
}

func (f *fakeHealthCheckClient) MemberList(ctx context.Context, opts ...clientv3.OpOption) (*clientv3.MemberListResponse, error) {
	return f.memberListResp, nil
}

func (f *fakeHealthCheckClient) Close() error {
	return nil
}
