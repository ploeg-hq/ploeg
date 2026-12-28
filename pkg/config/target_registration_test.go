package config

import "testing"

func TestExcludeNamesARepositoryOrEverythingUnderAPath(t *testing.T) {
	r := &TargetRegistration{Exclude: []string{"acme/Platform/*", "acme/deploy"}}
	for repository, want := range map[string]bool{
		"acme/platform/cluster":      true,
		"ACME/platform/tools/deploy": true,
		"acme/platform":              false,
		"acme/platform-docs/site":    false,
		"acme/deploy":                true,
		"acme/deploy-notes":          false,
		"acme/shop":                  false,
	} {
		if got := r.Excludes(repository); got != want {
			t.Errorf("Excludes(%q) = %v, want %v", repository, got, want)
		}
	}
	if (*TargetRegistration)(nil).Excludes("acme/shop") {
		t.Error("no targetRegistration excludes something")
	}
}

func TestExcludeRefusesWhatNamesNoRepository(t *testing.T) {
	for _, entry := range []string{"", "*", "acme", "acme/*/deploy", "acme/dep*", "https://gitlab.com/acme/shop", "acme/", "/acme/shop"} {
		f := &File{TargetRegistration: &TargetRegistration{Exclude: []string{entry}}}
		if f.validateTargetRegistration() == nil {
			t.Errorf("exclude %q is accepted", entry)
		}
	}
	twice := &File{TargetRegistration: &TargetRegistration{Exclude: []string{"acme/shop", "Acme/Shop"}}}
	if twice.validateTargetRegistration() == nil {
		t.Error("the same repository twice is accepted")
	}
	good := &File{TargetRegistration: &TargetRegistration{Exclude: []string{"acme/shop", "acme/*", "acme/platform/tools/*"}}}
	if err := good.validateTargetRegistration(); err != nil {
		t.Error(err)
	}
}
