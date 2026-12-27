package apple

import (
	"net/http"
	"testing"
)

func TestSetupRedirectRequiresNewOrigin(t *testing.T) {
	const path = "/setup/ws/1/accountLogin"
	const current = "https://setup.icloud.com" + path
	for _, tc := range []struct {
		location                    string
		region                      Region
		partition, approved, follow bool
	}{
		{path, "", false, false, false},
		{"//p68-setup.icloud.com" + path, "", false, false, false},
		{"https://p68-setup.icloud.com" + path, RegionGlobal, true, true, true},
		{"https://setup.icloud.com.cn" + path, RegionChina, false, true, true},
		{current + "?dsid=2", RegionGlobal, false, true, false},
	} {
		t.Run(tc.location, func(t *testing.T) {
			client := &Client{endpoints: map[Region]Endpoints{
				RegionGlobal: {Setup: "https://setup.icloud.com/setup/ws/1"},
				RegionChina:  {Setup: "https://setup.icloud.com.cn/setup/ws/1"},
			}}
			op := &operation{owner: client, session: &Session{}}
			op.setRegion(RegionGlobal)
			target, region, partition, ok := op.parseApprovedSetupLocation(tc.location, "accountLogin", nil)
			if ok != tc.approved || region != tc.region || partition != tc.partition || (ok && target != tc.location) {
				t.Fatalf("parse: target=%q region=%q partition=%t approved=%t", target, region, partition, ok)
			}
			response := responseData{status: http.StatusTemporaryRedirect, header: http.Header{"Location": {tc.location}}}
			seen := map[string]bool{current + "?dsid=1": true}
			next, follow := op.nextSetupRedirectURL(response, "accountLogin", nil, seen)
			if follow != tc.follow || (follow && (next != target || op.session.Region != tc.region)) || (!follow && (next != "" || op.session.Region != RegionGlobal)) {
				t.Fatalf("redirect: next=%q region=%q follow=%t", next, op.session.Region, follow)
			}
		})
	}
}
