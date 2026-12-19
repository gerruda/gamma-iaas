package auth

import (
	"testing"

	"gamma-iaas/internal/domain"
)

func TestPolicyAccessFor(t *testing.T) {
	p := Policy{}
	svc := domain.Service{ID: "s1", GroupID: "g-billing"}
	admin := domain.User{ID: "u-admin", IsAdmin: true}
	owner := domain.User{ID: "u-owner"}
	foreign := domain.User{ID: "u-foreign"}
	ownerMemberships := []domain.Membership{{UserID: "u-owner", GroupID: "g-billing", Role: domain.RoleOwner}}
	foreignMemberships := []domain.Membership{{UserID: "u-foreign", GroupID: "g-trading", Role: domain.RoleMember}}

	t.Run("admin gets full access to any service", func(t *testing.T) {
		got := p.AccessFor(admin, nil, svc)
		if !got.CanViewBasic || !got.CanViewFull || !got.CanManage {
			t.Fatalf("admin access = %+v, want all true", got)
		}
	})

	t.Run("group member manages own service", func(t *testing.T) {
		got := p.AccessFor(owner, ownerMemberships, svc)
		if !got.CanViewBasic || !got.CanViewFull || !got.CanManage {
			t.Fatalf("owner access = %+v, want all true", got)
		}
	})

	t.Run("foreign user sees only basic card", func(t *testing.T) {
		got := p.AccessFor(foreign, foreignMemberships, svc)
		if !got.CanViewBasic {
			t.Fatalf("foreign CanViewBasic = false, want true")
		}
		if got.CanViewFull || got.CanManage {
			t.Fatalf("foreign access = %+v, want read-only basic", got)
		}
	})

	t.Run("user without memberships sees only basic card", func(t *testing.T) {
		got := p.AccessFor(foreign, nil, svc)
		if !got.CanViewBasic || got.CanViewFull || got.CanManage {
			t.Fatalf("no-membership access = %+v, want basic only", got)
		}
	})
}

func TestIsMemberIsOwner(t *testing.T) {
	ms := []domain.Membership{
		{UserID: "u1", GroupID: "g1", Role: domain.RoleOwner},
		{UserID: "u2", GroupID: "g2", Role: domain.RoleMember},
	}
	if !IsMember(ms, "g1") || !IsMember(ms, "g2") {
		t.Fatal("IsMember should be true for existing groups")
	}
	if IsMember(ms, "g3") {
		t.Fatal("IsMember should be false for unknown group")
	}
	if !IsOwner(ms, "g1") {
		t.Fatal("IsOwner should be true for g1")
	}
	if IsOwner(ms, "g2") {
		t.Fatal("IsOwner should be false for member-only group g2")
	}
}
