package main

import (
	"fmt"
	"sync"
	"time"

	"go.uber.org/zap"

	"go.etcd.io/etcd/api/v3/etcdserverpb"
	"go.etcd.io/etcd/api/v3/v3rpc/rpctypes"
	"go.etcd.io/etcd/client/pkg/v3/logutil"
	clientv3 "go.etcd.io/etcd/client/v3"

	"github.com/ahrtr/etcd-defrag/internal/config"
)

func memberList(gcfg config.GlobalConfig) (*clientv3.MemberListResponse, error) {
	cfgSpec := gcfg.ClientConfigWithoutEndpoints()
	eps, err := endpointsFromCmd(gcfg)
	if err != nil {
		return nil, err
	}
	cfgSpec.Endpoints = eps

	c, err := createClient(cfgSpec)
	if err != nil {
		return nil, err
	}

	ctx, cancel := commandCtx(gcfg.CommandTimeout)
	defer func() {
		c.Close()
		cancel()
	}()

	members, err := c.MemberList(ctx)
	if err != nil {
		return nil, err
	}

	return members, nil
}

type epHealth struct {
	Ep     string `json:"endpoint"`
	Health bool   `json:"health"`
	Took   string `json:"took"`
	Error  string `json:"error,omitempty"`
}

func (eh epHealth) String() string {
	return fmt.Sprintf("endpoint: %s, health: %t, took: %s, error: %s", eh.Ep, eh.Health, eh.Took, eh.Error)
}

func clusterHealth(gcfg config.GlobalConfig) ([]epHealth, error) {
	var (
		eps []string
		err error
	)

	if gcfg.SkipHealthcheckClusterEndpoints {
		eps, err = endpoints(gcfg)
	} else {
		eps, err = endpointsFromCluster(gcfg)
	}

	if err != nil {
		return nil, err
	}
	lg, err := logutil.CreateDefaultZapLogger(zap.InfoLevel)
	if err != nil {
		return nil, err
	}

	cfgSpec := gcfg.ClientConfigWithoutEndpoints()
	var cfgs []*clientv3.Config
	for _, ep := range eps {
		cfg, err := clientv3.NewClientConfig(&clientv3.ConfigSpec{
			Endpoints:        []string{ep},
			DialTimeout:      cfgSpec.DialTimeout,
			KeepAliveTime:    cfgSpec.KeepAliveTime,
			KeepAliveTimeout: cfgSpec.KeepAliveTimeout,
			Secure:           cfgSpec.Secure,
			Auth:             cfgSpec.Auth,
		}, lg)
		if err != nil {
			return nil, err
		}
		cfgs = append(cfgs, cfg)
	}

	healthCh := make(chan epHealth, len(eps))

	var wg sync.WaitGroup
	for _, cfg := range cfgs {
		wg.Add(1)
		go func(cfg *clientv3.Config) {
			defer wg.Done()

			ep := cfg.Endpoints[0]
			cfg.Logger = lg.Named("client")
			cli, err := clientv3.New(*cfg)
			if err != nil {
				healthCh <- epHealth{Ep: ep, Health: false, Error: err.Error()}
				return
			}
			startTS := time.Now()
			ctx, cancel := commandCtx(gcfg.CommandTimeout)
			defer func() {
				cli.Close()
				cancel()
			}()
			// get a random key. As long as we can get the response
			// without an error, the endpoint is health.
			_, err = cli.Get(ctx, "health")
			eh := epHealth{Ep: ep, Health: false, Took: time.Since(startTS).String()}
			if err == nil || err == rpctypes.ErrPermissionDenied {
				eh.Health = true
			} else {
				eh.Error = err.Error()
			}

			if eh.Health {
				resp, err := cli.AlarmList(ctx)
				if err == nil && len(resp.Alarms) > 0 {
					eh.Health = false
					eh.Error = "Active Alarm(s): "
					for _, v := range resp.Alarms {
						switch v.Alarm {
						case etcdserverpb.AlarmType_NOSPACE:
							// We ignore AlarmType_NOSPACE, and we need to
							// continue to perform defragmentation.
							eh.Health = true
							eh.Error = eh.Error + "NOSPACE "
						case etcdserverpb.AlarmType_CORRUPT:
							eh.Error = eh.Error + "CORRUPT "
						default:
							eh.Error = eh.Error + "UNKNOWN "
						}
					}
				} else if err != nil {
					eh.Health = false
					eh.Error = "Unable to fetch the alarm list"
				}
			}
			healthCh <- eh
		}(cfg)
	}
	wg.Wait()
	close(healthCh)

	var healthList []epHealth
	for h := range healthCh {
		healthList = append(healthList, h)
	}

	return healthList, nil
}

type epStatus struct {
	Ep   string                   `json:"Endpoint"`
	Resp *clientv3.StatusResponse `json:"Status"`
}

func (es epStatus) String() string {
	return fmt.Sprintf("endpoint: %s, dbSize: %d, dbSizeInUse: %d, memberId: %x, leader: %x, revision: %d, term: %d, index: %d",
		es.Ep, es.Resp.DbSize, es.Resp.DbSizeInUse, es.Resp.Header.MemberId, es.Resp.Leader, es.Resp.Header.Revision, es.Resp.RaftTerm, es.Resp.RaftIndex)
}

// storageQuotaBytes returns the storage quota of the member. etcd v3.6+
// reports its quota (--quota-backend-bytes, or the default value if it
// isn't configured) in the endpoint status response. The value of
// --etcd-storage-quota-bytes is used when the member doesn't report a
// quota, which is the case for etcd v3.5 and for a member with the quota
// disabled.
func (es epStatus) storageQuotaBytes(gcfg config.GlobalConfig) int64 {
	if es.Resp != nil && es.Resp.DbSizeQuota > 0 {
		return es.Resp.DbSizeQuota
	}
	return gcfg.EtcdStorageQuotaBytes
}

func membersStatus(gcfg config.GlobalConfig) ([]epStatus, error) {
	eps, err := endpoints(gcfg)
	if err != nil {
		return nil, err
	}

	var statusList []epStatus
	for _, ep := range eps {
		status, err := memberStatus(gcfg, ep)
		if err != nil {
			return nil, fmt.Errorf("failed to get member(%q) status: %w", ep, err)
		}
		statusList = append(statusList, status)
	}

	return statusList, nil
}

func memberStatus(gcfg config.GlobalConfig, ep string) (epStatus, error) {
	cfgSpec := gcfg.ClientConfigWithoutEndpoints()
	cfgSpec.Endpoints = []string{ep}
	c, err := createClient(cfgSpec)
	if err != nil {
		return epStatus{}, fmt.Errorf("failed to createClient: %w", err)
	}

	ctx, cancel := commandCtx(gcfg.CommandTimeout)
	defer func() {
		c.Close()
		cancel()
	}()
	resp, err := c.Status(ctx, ep)

	return epStatus{Ep: ep, Resp: resp}, err
}

func compact(gcfg config.GlobalConfig, rev int64, ep string) error {
	cfgSpec := gcfg.ClientConfigWithoutEndpoints()
	cfgSpec.Endpoints = []string{ep}
	c, err := createClient(cfgSpec)
	if err != nil {
		return err
	}

	ctx, cancel := commandCtx(gcfg.CommandTimeout)
	defer func() {
		c.Close()
		cancel()
	}()

	_, err = c.Compact(ctx, rev, []clientv3.CompactOption{clientv3.WithCompactPhysical()}...)
	return err
}

func defragment(gcfg config.GlobalConfig, ep string) error {
	cfgSpec := gcfg.ClientConfigWithoutEndpoints()
	cfgSpec.Endpoints = []string{ep}
	c, err := createClient(cfgSpec)
	if err != nil {
		return err
	}

	ctx, cancel := commandCtx(gcfg.CommandTimeout)
	defer func() {
		c.Close()
		cancel()
	}()

	_, err = c.Defragment(ctx, ep)
	return err
}

func transferLeadership(gcfg config.GlobalConfig, leaderEp string, transfereeID uint64) error {
	cfgSpec := gcfg.ClientConfigWithoutEndpoints()
	cfgSpec.Endpoints = []string{leaderEp}
	c, err := createClient(cfgSpec)
	if err != nil {
		return fmt.Errorf("failed to create client for leader endpoint %s: %w", leaderEp, err)
	}

	ctx, cancel := commandCtx(gcfg.CommandTimeout)
	defer func() {
		c.Close()
		cancel()
	}()

	_, err = c.MoveLeader(ctx, transfereeID)
	if err != nil {
		return err
	}

	return nil
}

// noSpaceAlarms gets all NOSPACE alarms from the cluster
func noSpaceAlarms(gcfg config.GlobalConfig) ([]*etcdserverpb.AlarmMember, error) {
	eps, err := endpoints(gcfg)
	if err != nil {
		return nil, err
	}

	cfgSpec := gcfg.ClientConfigWithoutEndpoints()
	cfgSpec.Endpoints = eps
	c, err := createClient(cfgSpec)
	if err != nil {
		return nil, err
	}

	ctx, cancel := commandCtx(gcfg.CommandTimeout)
	defer func() {
		c.Close()
		cancel()
	}()

	l, err := c.AlarmList(ctx)
	if err != nil {
		return nil, err
	}

	// Filter out NOSPACE alarms
	var nospaceAlarms []*etcdserverpb.AlarmMember
	for _, alarm := range l.Alarms {
		if alarm.Alarm == etcdserverpb.AlarmType_NOSPACE {
			nospaceAlarms = append(nospaceAlarms, alarm)
		}
	}
	return nospaceAlarms, nil
}

// disAlarmNoSpaceAlarms disalarms the provided NOSPACE alarms
func disAlarmNoSpaceAlarms(gcfg config.GlobalConfig, nospaceAlarms []*etcdserverpb.AlarmMember) error {
	if len(nospaceAlarms) == 0 {
		return nil // No NOSPACE alarms to disalarm
	}

	eps, err := endpoints(gcfg)
	if err != nil {
		return err
	}

	cfgSpec := gcfg.ClientConfigWithoutEndpoints()
	cfgSpec.Endpoints = eps
	c, err := createClient(cfgSpec)
	if err != nil {
		return err
	}

	ctx, cancel := commandCtx(gcfg.CommandTimeout)
	defer func() {
		c.Close()
		cancel()
	}()

	failMembers := make([]uint64, 0, len(nospaceAlarms))
	for _, alarm := range nospaceAlarms {
		_, err = c.AlarmDisarm(ctx, &clientv3.AlarmMember{
			MemberID: alarm.MemberID,
			Alarm:    etcdserverpb.AlarmType_NOSPACE,
		})
		if err != nil {
			failMembers = append(failMembers, alarm.MemberID)
			continue
		}
	}

	if len(failMembers) > 0 {
		return fmt.Errorf("failed to disalarm NOSPACE alarms for members %v", failMembers)
	}
	return nil
}
