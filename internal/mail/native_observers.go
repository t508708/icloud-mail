package mail

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/emersion/go-imap/v2/imapclient"
)

const maxNativeIMAPObservers = 16

type nativeIMAPObservers struct {
	mu     sync.Mutex
	ctx    context.Context
	cancel context.CancelFunc
	slots  chan struct{}
	closed bool
	wg     sync.WaitGroup
}

func (o *nativeIMAPObservers) start(observe func(context.Context)) bool {
	if o == nil {
		return false
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.closed {
		return false
	}
	if o.ctx == nil {
		o.ctx, o.cancel = context.WithCancel(context.Background())
		o.slots = make(chan struct{}, maxNativeIMAPObservers)
	}
	select {
	case o.slots <- struct{}{}:
	default:
		return false
	}
	o.wg.Add(1)
	go func() {
		defer o.wg.Done()
		defer func() { <-o.slots }()
		observe(o.ctx)
	}()
	return true
}

// Close cancels slow authentication observations and joins their socket owners.
// Once closed, the fetcher accepts no further background observations.
func (f *Fetcher) Close() {
	if f == nil {
		return
	}
	f.connections.close()
	o := &f.nativeObservers
	o.mu.Lock()
	o.closed = true
	if o.cancel != nil {
		o.cancel()
	}
	o.mu.Unlock()
	o.wg.Wait()
}

func observeNativeIMAP(ctx context.Context, client *imapclient.Client, done <-chan error, deny func(context.Context) error) {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { _ = client.Close() })
	defer stop()
	defer client.Close()
	err := <-done
	if ctx.Err() == nil && err != nil && deny != nil &&
		(nativeAuthenticationFailed(err) || errors.Is(err, errNativeAuthUnsupported)) {
		denyCtx, denyCancel := context.WithTimeout(ctx, 15*time.Second)
		defer denyCancel()
		_ = deny(denyCtx)
	}
}
