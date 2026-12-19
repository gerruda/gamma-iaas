package server

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/reflection"
	"google.golang.org/grpc/status"

	pb "gamma-iaas/api/proto"
	"gamma-iaas/internal/auth"
	"gamma-iaas/internal/domain"
	"gamma-iaas/internal/store"
)

// NewGRPCServer создаёт gRPC-сервер портала с рефлексией (grpcurl работает
// без локальных .proto). Аутентификация — через metadata x-session-id или
// authorization: Bearer <session>.
func (s *Server) NewGRPCServer() *grpc.Server {
	gs := grpc.NewServer()
	pb.RegisterCatalogServiceServer(gs, &grpcCatalog{s: s})
	pb.RegisterOperationsServiceServer(gs, &grpcOperations{s: s})
	pb.RegisterAiServiceServer(gs, &grpcAI{s: s})
	reflection.Register(gs)
	return gs
}

// grpcAuth достаёт пользователя и членства из metadata запроса.
func (s *Server) grpcAuth(ctx context.Context) (domain.User, []domain.Membership, error) {
	md, ok := metadata.FromIncomingContext(ctx)
	if !ok {
		return domain.User{}, nil, status.Error(codes.Unauthenticated, "missing metadata")
	}
	sid := ""
	if vals := md.Get("x-session-id"); len(vals) > 0 {
		sid = strings.TrimSpace(vals[0])
	}
	if sid == "" {
		if vals := md.Get("authorization"); len(vals) > 0 {
			sid = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(vals[0]), "Bearer "))
		}
	}
	if sid == "" {
		return domain.User{}, nil, status.Error(codes.Unauthenticated, "missing session: use metadata x-session-id or authorization: Bearer <session>")
	}
	sess, ok := s.sessions.Get(sid)
	if !ok {
		return domain.User{}, nil, status.Error(codes.Unauthenticated, "invalid session")
	}
	user, err := s.store.GetUser(sess.UserID)
	if err != nil {
		return domain.User{}, nil, status.Error(codes.Unauthenticated, "user not found")
	}
	ms, err := s.store.ListMembershipsByUser(user.ID)
	if err != nil {
		return domain.User{}, nil, status.Error(codes.Internal, "failed to load memberships")
	}
	return user, ms, nil
}

func (s *Server) pbService(user domain.User, ms []domain.Membership, svc domain.Service, groupNames map[string]string, full bool) *pb.Service {
	acc := s.policy.AccessFor(user, ms, svc)
	out := &pb.Service{
		Id:          svc.ID,
		GroupId:     svc.GroupID,
		GroupName:   groupNames[svc.GroupID],
		Name:        svc.Name,
		Slug:        svc.Slug,
		Description: svc.Description,
		Status:      string(svc.Status),
		DocsUrl:     svc.DocsURL,
		GrafanaUrl:  svc.GrafanaURL,
		ProtoFiles:  svc.ProtoFiles,
		IsOwn:       acc.CanManage,
		CanManage:   acc.CanManage,
	}
	if full && acc.CanViewFull {
		out.EtcdPrefix = svc.EtcdPrefix
		out.RepoUrl = svc.RepoURL
		if res, err := s.store.ListResourcesByService(svc.ID); err == nil {
			for _, r := range res {
				out.Resources = append(out.Resources, &pb.Resource{
					Id: r.ID, Type: string(r.Type), Name: r.Name, Status: r.Status,
				})
			}
		}
		if pods, err := s.store.ListPodsByService(svc.ID); err == nil {
			for _, p := range pods {
				out.Pods = append(out.Pods, &pb.Pod{
					Id: p.ID, Name: p.Name, Namespace: p.Namespace,
					Status: p.Status, Image: p.Image, Restarts: int32(p.Restarts),
				})
			}
		}
	}
	return out
}

type grpcCatalog struct {
	pb.UnimplementedCatalogServiceServer
	s *Server
}

func (g *grpcCatalog) ListServices(ctx context.Context, req *pb.ListServicesRequest) (*pb.ListServicesResponse, error) {
	user, ms, err := g.s.grpcAuth(ctx)
	if err != nil {
		return nil, err
	}
	groupNames, err := g.s.groupNameMap()
	if err != nil {
		return nil, status.Error(codes.Internal, "failed to load groups")
	}
	services, err := g.s.store.ListServices()
	if err != nil {
		return nil, status.Error(codes.Internal, "failed to load services")
	}
	resp := &pb.ListServicesResponse{}
	for _, svc := range services {
		if req.GetGroupId() != "" && svc.GroupID != req.GetGroupId() {
			continue
		}
		resp.Services = append(resp.Services, g.s.pbService(user, ms, svc, groupNames, false))
	}
	return resp, nil
}

func (g *grpcCatalog) GetService(ctx context.Context, req *pb.GetServiceRequest) (*pb.Service, error) {
	user, ms, err := g.s.grpcAuth(ctx)
	if err != nil {
		return nil, err
	}
	svc, err := g.s.store.GetService(req.GetId())
	if errors.Is(err, store.ErrNotFound) {
		return nil, status.Error(codes.NotFound, "service not found")
	}
	if err != nil {
		return nil, status.Error(codes.Internal, "failed to load service")
	}
	groupNames, err := g.s.groupNameMap()
	if err != nil {
		return nil, status.Error(codes.Internal, "failed to load groups")
	}
	return g.s.pbService(user, ms, svc, groupNames, true), nil
}

type grpcOperations struct {
	pb.UnimplementedOperationsServiceServer
	s *Server
}

func pbOperation(op domain.Operation) *pb.Operation {
	out := &pb.Operation{
		Id:             op.ID,
		IdempotencyKey: op.IdempotencyKey,
		GroupId:        op.GroupID,
		ServiceId:      op.ServiceID,
		Type:           op.Type,
		Status:         string(op.Status),
		Error:          op.Error,
		CreatedAtUnix:  op.CreatedAt.Unix(),
		UpdatedAtUnix:  op.UpdatedAt.Unix(),
	}
	for _, st := range op.Steps {
		out.Steps = append(out.Steps, &pb.OperationStep{
			Name: st.Name, Status: string(st.Status), Message: st.Message,
		})
	}
	if op.Result != nil {
		if b, err := json.Marshal(op.Result); err == nil {
			out.ResultJson = string(b)
		}
	}
	return out
}

func (g *grpcOperations) GetOperation(ctx context.Context, req *pb.GetOperationRequest) (*pb.Operation, error) {
	user, ms, err := g.s.grpcAuth(ctx)
	if err != nil {
		return nil, err
	}
	op, err := g.s.store.GetOperation(req.GetId())
	if errors.Is(err, store.ErrNotFound) {
		return nil, status.Error(codes.NotFound, "operation not found")
	}
	if err != nil {
		return nil, status.Error(codes.Internal, "failed to load operation")
	}
	if !user.IsAdmin && !auth.IsMember(ms, op.GroupID) {
		return nil, status.Error(codes.PermissionDenied, "operation belongs to a foreign group")
	}
	return pbOperation(op), nil
}

func (g *grpcOperations) ListOperations(ctx context.Context, req *pb.ListOperationsRequest) (*pb.ListOperationsResponse, error) {
	user, ms, err := g.s.grpcAuth(ctx)
	if err != nil {
		return nil, err
	}
	var groupIDs []string
	groupFilter := req.GetGroupId()
	if groupFilter != "" {
		if !user.IsAdmin && !auth.IsMember(ms, groupFilter) {
			return nil, status.Error(codes.PermissionDenied, "operations of a foreign group are not available")
		}
		groupIDs = []string{groupFilter}
	} else if user.IsAdmin {
		groups, err := g.s.store.ListGroups()
		if err != nil {
			return nil, status.Error(codes.Internal, "failed to load groups")
		}
		for _, grp := range groups {
			groupIDs = append(groupIDs, grp.ID)
		}
	} else {
		for _, m := range ms {
			groupIDs = append(groupIDs, m.GroupID)
		}
	}

	var ops []domain.Operation
	for _, gid := range groupIDs {
		list, err := g.s.store.ListOperationsByGroup(gid)
		if err != nil {
			return nil, status.Error(codes.Internal, "failed to load operations")
		}
		ops = append(ops, list...)
	}
	sort.SliceStable(ops, func(i, j int) bool {
		if !ops[i].CreatedAt.Equal(ops[j].CreatedAt) {
			return ops[i].CreatedAt.After(ops[j].CreatedAt)
		}
		return ops[i].ID < ops[j].ID
	})
	resp := &pb.ListOperationsResponse{}
	for _, op := range ops {
		resp.Operations = append(resp.Operations, pbOperation(op))
	}
	return resp, nil
}

func (g *grpcOperations) RetryOperation(ctx context.Context, req *pb.RetryOperationRequest) (*pb.Operation, error) {
	user, ms, err := g.s.grpcAuth(ctx)
	if err != nil {
		return nil, err
	}
	op, err := g.s.store.GetOperation(req.GetId())
	if errors.Is(err, store.ErrNotFound) {
		return nil, status.Error(codes.NotFound, "operation not found")
	}
	if err != nil {
		return nil, status.Error(codes.Internal, "failed to load operation")
	}
	if !user.IsAdmin && !auth.IsMember(ms, op.GroupID) {
		return nil, status.Error(codes.PermissionDenied, "operation belongs to a foreign group")
	}
	if g.s.engine == nil {
		return nil, status.Error(codes.Unimplemented, "provisioning engine is not configured")
	}
	updated, err := g.s.engine.Retry(ctx, op.ID)
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	return pbOperation(updated), nil
}

type grpcAI struct {
	pb.UnimplementedAiServiceServer
	s *Server
}

func (g *grpcAI) Chat(ctx context.Context, req *pb.ChatRequest) (*pb.ChatResponse, error) {
	user, ms, err := g.s.grpcAuth(ctx)
	if err != nil {
		return nil, err
	}
	if g.s.aiChat == nil {
		return nil, status.Error(codes.Unimplemented, "AI assistant is not configured")
	}
	if strings.TrimSpace(req.GetGroupId()) == "" || strings.TrimSpace(req.GetMessage()) == "" {
		return nil, status.Error(codes.InvalidArgument, "group_id and message are required")
	}
	if !user.IsAdmin && !auth.IsMember(ms, req.GetGroupId()) {
		return nil, status.Error(codes.PermissionDenied, "cannot use AI assistant for a foreign group")
	}
	res, err := g.s.aiChat(ctx, user, ms, req.GetGroupId(), req.GetMessage())
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	out := &pb.ChatResponse{Reply: res.Reply, Action: res.Action}
	if res.Operation != nil {
		out.OperationId = res.Operation.ID
		out.OperationStatus = string(res.Operation.Status)
		if res.Operation.Result != nil {
			if b, jerr := json.Marshal(res.Operation.Result); jerr == nil {
				out.ResultJson = string(b)
			}
		}
	}
	return out, nil
}
