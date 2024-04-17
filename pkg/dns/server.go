package dns

import (
	"time"

	miekgdns "github.com/miekg/dns"
	log "github.com/sirupsen/logrus"
	"golang.org/x/sync/semaphore"
	"golang.org/x/time/rate"
	"k8s.io/apimachinery/pkg/util/cache"
)

var (
	maxConcurrent int64 = 1024
	logInterval         = 2 * time.Second
)

type server struct {
	dnsCache         *cache.LRUExpireCache
	localServer      string
	localClient      *miekgdns.Client
	forwardServer    string
	forwardClient    *miekgdns.Client
	needForward      func(domain string) bool
	afterForwardFunc func(msg *miekgdns.Msg)
	fwdSem           *semaphore.Weighted // Limit the number of concurrent external DNS requests in-flight
	logInterval      rate.Sometimes      // Rate-limit logging about hitting the fwdSem limit
}

func ListenAndServe(network, address string, localServer, forwardServer string, needForward func(domain string) bool, afterForwardFunc func(msg *miekgdns.Msg)) error {
	return miekgdns.ListenAndServe(address, network, &server{
		dnsCache:         cache.NewLRUExpireCache(1000),
		needForward:      needForward,
		localServer:      localServer,
		localClient:      &miekgdns.Client{Net: "udp", Timeout: time.Second * 30},
		forwardServer:    forwardServer,
		forwardClient:    &miekgdns.Client{Net: "udp", Timeout: time.Second * 30},
		afterForwardFunc: afterForwardFunc,
		fwdSem:           semaphore.NewWeighted(maxConcurrent),
		logInterval:      rate.Sometimes{Interval: logInterval},
	})
}

func (s *server) ServeDNS(w miekgdns.ResponseWriter, msg *miekgdns.Msg) {
	defer w.Close()
	if len(msg.Question) == 0 {
		return
	}
	var answer *miekgdns.Msg
	var err error
	if s.needForward(msg.Question[0].Name) {
		answer, _, err = s.forwardClient.Exchange(msg, s.forwardServer)
		s.afterForwardFunc(answer)
	} else {
		answer, _, err = s.localClient.Exchange(msg, s.localServer)
	}
	if err != nil {
		log.Warnf("lookup dns failed: %v", err)
	}
	if answer != nil {
		_ = w.WriteMsg(answer)
	} else {
		msg.Response = true
		_ = w.WriteMsg(msg)
	}
}
