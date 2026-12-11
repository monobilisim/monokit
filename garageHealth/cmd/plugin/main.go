//go:build plugin && linux

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/rpc"
	"os"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/hashicorp/go-plugin"
	"github.com/monobilisim/monokit/common"
	healthplugin "github.com/monobilisim/monokit/common/health/plugin"
	proto "github.com/monobilisim/monokit/common/health/pluginpb/proto"
	garageHealth "github.com/monobilisim/monokit/garageHealth"
	"github.com/muesli/termenv"
	"google.golang.org/grpc"
)

type HealthPlugin struct {
	plugin.GRPCPlugin
	Impl garageHealth.GarageHealthProvider
}

type garageHealthGRPCServer struct {
	Impl garageHealth.GarageHealthProvider
	proto.UnimplementedHealthProviderServer
}

func (s *garageHealthGRPCServer) Name(ctx context.Context, req *proto.Empty) (*proto.NameReply, error) {
	return &proto.NameReply{Name: s.Impl.Name()}, nil
}

func (s *garageHealthGRPCServer) Collect(ctx context.Context, req *proto.CollectRequest) (*proto.CollectReply, error) {
	rawData, err := s.Impl.Collect(req.Hostname)
	if err != nil {
		return nil, fmt.Errorf("plugin garageHealth Collect failed: %w", err)
	}

	healthData, ok := rawData.(*garageHealth.GarageHealthData)
	if !ok {
		return nil, fmt.Errorf("plugin garageHealth Collect returned unexpected data type: %T", rawData)
	}

	renderedString := garageHealth.RenderGarageHealthCLI(healthData, common.MonokitVersion)
	return &proto.CollectReply{Json: []byte(renderedString)}, nil
}

func (s *garageHealthGRPCServer) CollectStructured(ctx context.Context, req *proto.CollectRequest) (*proto.CollectStructuredReply, error) {
	rawData, err := s.Impl.Collect(req.Hostname)
	if err != nil {
		return nil, fmt.Errorf("plugin garageHealth CollectStructured failed: %w", err)
	}

	healthData, ok := rawData.(*garageHealth.GarageHealthData)
	if !ok {
		return nil, fmt.Errorf("plugin garageHealth CollectStructured returned unexpected data type: %T", rawData)
	}

	jsonData, err := json.Marshal(healthData)
	if err != nil {
		return nil, fmt.Errorf("plugin garageHealth CollectStructured JSON marshal failed: %w", err)
	}

	return &proto.CollectStructuredReply{Json: jsonData}, nil
}

func (p *HealthPlugin) GRPCServer(broker *plugin.GRPCBroker, s *grpc.Server) error {
	proto.RegisterHealthProviderServer(s, &garageHealthGRPCServer{Impl: p.Impl})
	return nil
}

func (p *HealthPlugin) GRPCClient(ctx context.Context, broker *plugin.GRPCBroker, c *grpc.ClientConn) (interface{}, error) {
	return proto.NewHealthProviderClient(c), nil
}

func (p *HealthPlugin) Server(*plugin.MuxBroker) (interface{}, error) {
	return nil, fmt.Errorf("netrpc server not implemented for gRPC plugin")
}

func (p *HealthPlugin) Client(*plugin.MuxBroker, *rpc.Client) (interface{}, error) {
	return nil, fmt.Errorf("netrpc client not implemented for gRPC plugin")
}

func main() {
	common.ScriptName = "garageHealth"
	// Skip the global lockfile so plugin startup never collides with the host process during handshake.
	common.IgnoreLockfile = true
	common.Init()

	noColorEnv := strings.ToLower(os.Getenv("MONOKIT_NOCOLOR"))
	if noColorEnv != "1" && noColorEnv != "true" {
		lipgloss.SetColorProfile(termenv.TrueColor)
	}

	pluginMap := map[string]plugin.Plugin{
		"provider": &HealthPlugin{Impl: garageHealth.GarageHealthProvider{}},
	}

	handshake := plugin.HandshakeConfig{
		ProtocolVersion:  1,
		MagicCookieKey:   "MONOKIT_HEALTH",
		MagicCookieValue: "1",
	}

	healthplugin.ExitWhenParentDies(5 * time.Second)

	plugin.Serve(&plugin.ServeConfig{
		HandshakeConfig: handshake,
		Plugins:         pluginMap,
		GRPCServer:      plugin.DefaultGRPCServer,
	})
}
