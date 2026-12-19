package pluginv1

import (
	"context"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/emptypb"
	"google.golang.org/protobuf/types/known/structpb"
)

const (
	webPluginGetInfoMethod = "/sub2api.plugin.v1.WebPlugin/GetInfo"
	webPluginHealthMethod  = "/sub2api.plugin.v1.WebPlugin/Health"
	webPluginHandleMethod  = "/sub2api.plugin.v1.WebPlugin/Handle"
)

// WebPluginServer is the wire contract for an HTTP application plugin. The
// request and response schemas are documented by WebRequestStruct and
// WebResponseStruct below.
type WebPluginServer interface {
	GetInfo(context.Context, *emptypb.Empty) (*structpb.Struct, error)
	Health(context.Context, *emptypb.Empty) (*structpb.Struct, error)
	Handle(context.Context, *structpb.Struct) (*structpb.Struct, error)
}

type WebPluginClient interface {
	GetInfo(context.Context, *emptypb.Empty, ...grpc.CallOption) (*structpb.Struct, error)
	Health(context.Context, *emptypb.Empty, ...grpc.CallOption) (*structpb.Struct, error)
	Handle(context.Context, *structpb.Struct, ...grpc.CallOption) (*structpb.Struct, error)
}

type webPluginClient struct{ cc grpc.ClientConnInterface }

func NewWebPluginClient(cc grpc.ClientConnInterface) WebPluginClient { return &webPluginClient{cc: cc} }

func (c *webPluginClient) GetInfo(ctx context.Context, req *emptypb.Empty, opts ...grpc.CallOption) (*structpb.Struct, error) {
	out := new(structpb.Struct)
	err := c.cc.Invoke(ctx, webPluginGetInfoMethod, req, out, opts...)
	return out, err
}

func (c *webPluginClient) Health(ctx context.Context, req *emptypb.Empty, opts ...grpc.CallOption) (*structpb.Struct, error) {
	out := new(structpb.Struct)
	err := c.cc.Invoke(ctx, webPluginHealthMethod, req, out, opts...)
	return out, err
}

func (c *webPluginClient) Handle(ctx context.Context, req *structpb.Struct, opts ...grpc.CallOption) (*structpb.Struct, error) {
	out := new(structpb.Struct)
	err := c.cc.Invoke(ctx, webPluginHandleMethod, req, out, opts...)
	return out, err
}

func RegisterWebPluginServer(s grpc.ServiceRegistrar, srv WebPluginServer) {
	s.RegisterService(&WebPlugin_ServiceDesc, srv)
}

func webPluginUnaryHandler(method string, invoke func(WebPluginServer, context.Context, any) (any, error)) grpc.MethodDesc {
	return grpc.MethodDesc{
		MethodName: method,
		Handler: func(srv any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
			var req any
			if method == "Handle" {
				req = new(structpb.Struct)
			} else {
				req = new(emptypb.Empty)
			}
			if err := dec(req); err != nil {
				return nil, err
			}
			if interceptor == nil {
				return invoke(srv.(WebPluginServer), ctx, req)
			}
			info := &grpc.UnaryServerInfo{Server: srv, FullMethod: "/sub2api.plugin.v1.WebPlugin/" + method}
			handler := func(ctx context.Context, request any) (any, error) {
				return invoke(srv.(WebPluginServer), ctx, request)
			}
			return interceptor(ctx, req, info, handler)
		},
	}
}

var WebPlugin_ServiceDesc = grpc.ServiceDesc{
	ServiceName: "sub2api.plugin.v1.WebPlugin",
	HandlerType: (*WebPluginServer)(nil),
	Methods: []grpc.MethodDesc{
		webPluginUnaryHandler("GetInfo", func(s WebPluginServer, c context.Context, r any) (any, error) {
			return s.GetInfo(c, r.(*emptypb.Empty))
		}),
		webPluginUnaryHandler("Health", func(s WebPluginServer, c context.Context, r any) (any, error) { return s.Health(c, r.(*emptypb.Empty)) }),
		webPluginUnaryHandler("Handle", func(s WebPluginServer, c context.Context, r any) (any, error) {
			return s.Handle(c, r.(*structpb.Struct))
		}),
	},
}
