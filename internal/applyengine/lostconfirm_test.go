package applyengine

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/ubus"
)

// losingConfirm dials the device through a link that delivers the first
// confirm and loses its reply.
func losingConfirm(t *testing.T) *ubus.Client { return losing(t, `"confirm"`, 0) }

// losing dials the device through a link that delivers one call naming what,
// after skip others, and loses its reply.
func losing(t *testing.T, what string, skip int32) *ubus.Client {
	t.Helper()
	var seen atomic.Int32
	link := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		res, err := http.Post("http://"+mockAddr+r.URL.Path, "application/json", bytes.NewReader(body))
		if err != nil {
			t.Error(err)
			return
		}
		defer res.Body.Close()
		if bytes.Contains(body, []byte(what)) && seen.Add(1) == skip+1 {
			_, _ = io.Copy(io.Discard, res.Body)
			panic(http.ErrAbortHandler)
		}
		_, _ = io.Copy(w, res.Body)
	}))
	t.Cleanup(link.Close)
	c := ubus.New(ubus.Options{Host: strings.TrimPrefix(link.URL, "http://")})
	if err := c.Login(context.Background(), "root", "good"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c
}

func TestAConfirmWhoseReplyWasLostCounts(t *testing.T) {
	c := losingConfirm(t)
	seed(t, c, "oonfeewrt_probe", "BEFORE")
	res, err := fastEngine().Apply(context.Background(), c, plan("oonfeewrt_probe", "KEPT"), func(context.Context, *ubus.Client) error { return nil })
	if err != nil || res.Outcome != Applied || res.Stranded {
		t.Fatalf("the device kept the change: %+v, %v", res, err)
	}
}

func TestAKeptChangeThatIsNotHealthyIsNotApplied(t *testing.T) {
	c := losingConfirm(t)
	seed(t, c, "oonfeewrt_probe", "BEFORE")
	checks := 0
	res, err := fastEngine().Apply(context.Background(), c, plan("oonfeewrt_probe", "BROKEN"), func(context.Context, *ubus.Client) error {
		if checks++; checks > 1 {
			return errors.New("the network went down")
		}
		return nil
	})
	if err != nil || res.Outcome != Unknown || !res.Stranded || !strings.Contains(res.Reason, "STILL PRESENT") ||
		!strings.Contains(res.Reason, "will not revert by itself") || !strings.Contains(res.Reason, "applying the previous model") ||
		!strings.Contains(res.Reason, "went down") {
		t.Fatalf("%+v, %v", res, err)
	}
}

func TestARevertedDeleteIsSeenAsReverted(t *testing.T) {
	c := dial(t)
	seed(t, c, "oonfeewrt_probe", "KEEP")
	p := Plan{Timeout: 2 * time.Second, Ops: []Op{{Kind: OpDelete, Config: "oonfeewrt_probe", Section: "probe"}}}
	res, err := fastEngine().Apply(context.Background(), c, p, func(context.Context, *ubus.Client) error { return errors.New("no") })
	if err != nil || res.Outcome != Reverted {
		t.Fatalf("%+v, %v", res, err)
	}
}

// The device applied it, armed the rollback, and could not say so. It is not
// enough to report a failed request: the change was live.
func TestALostAnswerToTheApplyIsFollowedUp(t *testing.T) {
	c := losing(t, `"rollback"`, 0)
	seed(t, c, "oonfeewrt_probe", "BEFORE")
	res, err := fastEngine().Apply(context.Background(), c, plan("oonfeewrt_probe", "LOST"), func(context.Context, *ubus.Client) error {
		t.Error("health ran although nobody can confirm")
		return nil
	})
	if err != nil || res.Outcome != Reverted || !strings.Contains(res.Reason, "answer to the apply was lost") {
		t.Fatalf("%+v, %v", res, err)
	}
	if got := marker(t, dial(t), "oonfeewrt_probe"); got != "BEFORE" {
		t.Fatalf("marker = %q", got)
	}
}

// One lost answer while looking must not turn a clean revert into an alarm.
func TestALostAnswerWhileVerifyingIsAskedAgain(t *testing.T) {
	// The first login opens the applying session; the second verifies.
	c := losing(t, `"login"`, 1)
	seed(t, c, "oonfeewrt_probe", "BEFORE")
	res, err := fastEngine().Apply(context.Background(), c, plan("oonfeewrt_probe", "BAD"), func(context.Context, *ubus.Client) error { return errors.New("no") })
	if err != nil || res.Outcome != Reverted || res.Stranded {
		t.Fatalf("%+v, %v", res, err)
	}
}
