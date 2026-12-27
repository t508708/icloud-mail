package applenative

import (
	"reflect"
	"testing"
)

func TestNormalizeAccountDeviceDisplay(t *testing.T) {
	for _, tc := range []struct{ name, model, raw, want string }{
		{"", "", "iOS 26", "iOS 26"},
		{"", "iPhone", "iOS 26.1", "iOS 26.1"},
		{"", "iPad", "iPadOS 26.0", "iPadOS 26.0"},
		{"", "", "iOS 18.5", "iOS 18.5"},
		{"", "", "iOS 27.0", "iOS 26 (Reported 27.0)"},
		{"", "", "iPadOS 27.2", "iPadOS 26 (Reported 27.2)"},
		{"", "iPad Pro", "27.2.1", "iPadOS 26 (Reported 27.2.1)"},
		{"", "iPad Pro", "iOS 27", "iOS 26 (Reported 27)"},
		{"iPhone", "", "27.0", "iOS 26 (Reported 27.0)"},
		{"", "MacBook", "27.0", "27.0"},
		{"", "Windows PC", "NT 6.2 (0,0)", "Windows 10/11"},
	} {
		t.Run(tc.model+tc.raw, func(t *testing.T) {
			got := NormalizeAccountDeviceDisplay(AccountDevice{Name: tc.name, ModelName: tc.model, OSVersion: tc.raw})
			if got.OSVersion != tc.want {
				t.Fatalf("OSVersion = %q, want %q", got.OSVersion, tc.want)
			}
			if tc.model == "Windows PC" && (got.ModelName != "Windows 10/11 PC" || got.Name != got.ModelName) {
				t.Fatalf("Windows labels: %q, %q", got.Name, got.ModelName)
			}
			if again := NormalizeAccountDeviceDisplay(got); !reflect.DeepEqual(again, got) {
				t.Fatalf("second pass changed %+v to %+v", got, again)
			}
		})
	}
}
