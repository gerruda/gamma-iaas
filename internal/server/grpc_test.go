package server

import (
	"context"
	"net"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	pb "gamma-iaas/api/proto"
	"gamma-iaas/internal/domain"
)

func newGRPCClient(t *testing.T, srv *Server) *grpc.ClientConn {
	t.Helper()
	lis := bufconn.Listen(1024 * 1024)
	gs := srv.NewGRPCServer()
	go func() { _ = gs.Serve(lis) }()
	t.Cleanup(gs.Stop)

	conn, err := grpc.DialContext(context.Background(), "bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return lis.DialContext(ctx)
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithBlock(),
	)
	if err != nil {
		t.Fatalf("dial bufconn: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func TestGRPCCatalogAuthAndRBAC(t *testing.T) {
	srv, _ := newTestServer(t)
	cookie := loginAs(t, srv, "dev-billing")
	sid := cookie.Value
	conn := newGRPCClient(t, srv)
	cat := pb.NewCatalogServiceClient(conn)

	t.Run("unauthenticated rejected", func(t *testing.T) {
		_, err := cat.ListServices(context.Background(), &pb.ListServicesRequest{})
		if status.Code(err) != codes.Unauthenticated {
			t.Fatalf("code=%v, want Unauthenticated (err=%v)", status.Code(err), err)
		}
	})

	ctx := metadata.AppendToOutgoingContext(context.Background(), "x-session-id", sid)

	t.Run("list services with RBAC flags", func(t *testing.T) {
		resp, err := cat.ListServices(ctx, &pb.ListServicesRequest{})
		if err != nil {
			t.Fatalf("ListServices: %v", err)
		}
		if len(resp.Services) != 2 {
			t.Fatalf("services=%d, want 2", len(resp.Services))
		}
		byID := map[string]*pb.Service{}
		for _, s := range resp.Services {
			byID[s.Id] = s
		}
		if !byID["svc-billing"].CanManage {
			t.Fatal("own service must be manageable")
		}
		if byID["svc-trading"].CanManage {
			t.Fatal("foreign service must not be manageable")
		}
	})

	t.Run("own service exposes resources and pods", func(t *testing.T) {
		svc, err := cat.GetService(ctx, &pb.GetServiceRequest{Id: "svc-billing"})
		if err != nil {
			t.Fatalf("GetService: %v", err)
		}
		if len(svc.Resources) != 1 || len(svc.Pods) != 1 {
			t.Fatalf("own service resources=%d pods=%d, want 1/1", len(svc.Resources), len(svc.Pods))
		}
		if svc.EtcdPrefix == "" {
			t.Fatal("own service must expose etcd_prefix")
		}
	})

	t.Run("foreign service is basic card only", func(t *testing.T) {
		svc, err := cat.GetService(ctx, &pb.GetServiceRequest{Id: "svc-trading"})
		if err != nil {
			t.Fatalf("GetService: %v", err)
		}
		if svc.CanManage {
			t.Fatal("foreign service must not be manageable")
		}
		if len(svc.Resources) != 0 || len(svc.Pods) != 0 || svc.EtcdPrefix != "" {
			t.Fatalf("foreign service leaks management data: resources=%d pods=%d etcd=%q",
				len(svc.Resources), len(svc.Pods), svc.EtcdPrefix)
		}
	})

	t.Run("missing service returns NotFound", func(t *testing.T) {
		_, err := cat.GetService(ctx, &pb.GetServiceRequest{Id: "nope"})
		if status.Code(err) != codes.NotFound {
			t.Fatalf("code=%v, want NotFound", status.Code(err))
		}
	})

	t.Run("operations RBAC", func(t *testing.T) {
		ops := pb.NewOperationsServiceClient(conn)
		resp, err := ops.ListOperations(ctx, &pb.ListOperationsRequest{})
		if err != nil {
			t.Fatalf("ListOperations: %v", err)
		}
		if len(resp.Operations) != 1 || resp.Operations[0].Id != "op-1" {
			t.Fatalf("operations=%v, want only op-1", resp.Operations)
		}
		_, err = ops.GetOperation(ctx, &pb.GetOperationRequest{Id: "op-2"})
		if status.Code(err) != codes.PermissionDenied {
			t.Fatalf("foreign op code=%v, want PermissionDenied", status.Code(err))
		}
	})

	t.Run("retry operation RBAC", func(t *testing.T) {
		ops := pb.NewOperationsServiceClient(conn)
		_, err := ops.RetryOperation(ctx, &pb.RetryOperationRequest{Id: "op-2"})
		if status.Code(err) != codes.PermissionDenied {
			t.Fatalf("foreign retry code=%v, want PermissionDenied", status.Code(err))
		}
		op, err := ops.RetryOperation(ctx, &pb.RetryOperationRequest{Id: "op-1"})
		if err != nil {
			t.Fatalf("own retry: %v", err)
		}
		if op.Id != "op-1" {
			t.Fatalf("retried op id=%q, want op-1", op.Id)
		}
	})
}

func TestGRPCAIChat(t *testing.T) {
	ts := newTestStore()
	srv := New(Options{Store: ts, AIChat: func(ctx context.Context, user domain.User, ms []domain.Membership, groupID, message string) (AIChatResult, error) {
		if groupID != "g-billing" || message != "нужен новый сервис с постгресом" {
			t.Errorf("unexpected hook args: %q / %q", groupID, message)
		}
		return AIChatResult{
			Reply:  "Виртуалка поднялась, адрес http://10.10.0.5:8080",
			Action: "create_service",
			Operation: &domain.Operation{
				ID: "op-ai", ServiceID: "svc-new", Status: domain.OpActive,
				Result: map[string]any{"address": "http://10.10.0.5:8080"},
			},
		}, nil
	}})
	cookie := loginAs(t, srv, "dev-billing")
	conn := newGRPCClient(t, srv)
	ai := pb.NewAiServiceClient(conn)

	ctx := metadata.AppendToOutgoingContext(context.Background(), "x-session-id", cookie.Value)
	resp, err := ai.Chat(ctx, &pb.ChatRequest{GroupId: "g-billing", Message: "нужен новый сервис с постгресом"})
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if resp.Action != "create_service" || resp.OperationId != "op-ai" || resp.OperationStatus != "active" {
		t.Fatalf("unexpected response: %+v", resp)
	}
	if !strings.Contains(resp.Reply, "10.10.0.5") || !strings.Contains(resp.ResultJson, "10.10.0.5") {
		t.Fatalf("reply/result missing address: reply=%q result=%q", resp.Reply, resp.ResultJson)
	}

	// Чужая группа — PermissionDenied ещё до вызова хука.
	if _, err := ai.Chat(ctx, &pb.ChatRequest{GroupId: "g-trading", Message: "привет"}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("foreign group code=%v, want PermissionDenied", status.Code(err))
	}
}
