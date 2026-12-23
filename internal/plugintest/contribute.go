package plugintest

import (
	"context"
	"encoding/base64"
	"fmt"
	"os"
	"strings"
	"testing"

	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

// Contributions says what a plugin with a DatagenProvider answers.
type Contributions struct {
	// Answers has the response for each surface, or for each surface and mode, such as
	// "environment.users add".
	Answers map[string]*pluginv1.ContributeResponse
	// NamePrefix, if set, is what every hostname begins with. The rest is the seed's
	// last two digits and the subject's index.
	NamePrefix string
	// Echo names an environment surface that it answers with what is in base. It gives
	// hyperconverged nodes a max_cluster_nodes of 32, since those in base have none.
	Echo string
	// Unsteady makes the answers for seeds and hostnames depend on the calls before.
	Unsteady bool
	// Crash names a surface at which the process ends.
	Crash string
	// Once makes it refuse each question after the first time.
	Once bool
	// Requests is a file to which it adds each request as a line that Requests can read.
	Requests string
}

type contributionsWire struct {
	Answers    map[string][]byte
	NamePrefix string
	Echo       string
	Unsteady   bool
	Crash      string
	Once       bool
	Requests   string
}

func (c Contributions) wire(t *testing.T) contributionsWire {
	t.Helper()
	w := contributionsWire{map[string][]byte{}, c.NamePrefix, c.Echo, c.Unsteady, c.Crash, c.Once, c.Requests}
	for surface, answer := range c.Answers {
		data, err := proto.Marshal(answer)
		require.NoError(t, err)
		w.Answers[surface] = data
	}
	return w
}

// Requests reads what a plugin has been asked to contribute.
func Requests(t *testing.T, path string) []*pluginv1.ContributeRequest {
	t.Helper()
	var out []*pluginv1.ContributeRequest
	for _, line := range Journal(t, path) {
		req := &pluginv1.ContributeRequest{}
		data, err := base64.StdEncoding.DecodeString(line)
		require.NoError(t, err)
		require.NoError(t, proto.Unmarshal(data, req))
		out = append(out, req)
	}
	return out
}

func (s *server) Contribute(_ context.Context, req *pluginv1.ContributeRequest) (*pluginv1.ContributeResponse, error) {
	surface := req.GetGrants()[0].GetSurface()
	mode := strings.ToLower(strings.TrimPrefix(req.GetGrants()[0].GetMode().String(), "CONTRIBUTION_MODE_"))
	if s.Contributions.Requests != "" {
		line, err := proto.Marshal(req)
		must(err)
		f, err := os.OpenFile(s.Contributions.Requests, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		must(err)
		_, err = fmt.Fprintln(f, base64.StdEncoding.EncodeToString(line))
		must(err)
		must(f.Close())
	}
	if err := s.step("contribute", surface+" "+mode); err != nil {
		return nil, err
	}
	if s.Contributions.Crash == surface {
		os.Exit(3)
	}
	if s.Contributions.Once && s.asked[surface+mode] {
		return nil, status.Error(codes.FailedPrecondition, "asked before")
	}
	if s.asked == nil {
		s.asked = map[string]bool{}
	}
	s.asked[surface+mode] = true
	s.calls++
	calls := uint64(0)
	if s.Contributions.Unsteady {
		calls = s.calls
	}
	resp := &pluginv1.ContributeResponse{}
	answer, ok := s.Contributions.Answers[surface+" "+mode]
	if !ok {
		answer, ok = s.Contributions.Answers[surface]
	}
	switch {
	case ok:
		must(proto.Unmarshal(answer, resp))
		for _, seed := range resp.GetSeeds() {
			seed.Seed += int64(calls) // #nosec G115 -- a few
		}
	case s.Contributions.Echo == surface:
		resp.Environment = proto.CloneOf(req.GetBase())
		field := resp.Environment.ProtoReflect().Descriptor().Fields().ByName("schema_version")
		for f := range resp.Environment.ProtoReflect().Range {
			if f != field && "environment."+string(f.Name()) != surface {
				resp.Environment.ProtoReflect().Clear(f)
			}
		}
		for _, n := range resp.Environment.GetHciNodes() {
			n.MaxClusterNodes, n.MaxFailedNodes = 32, proto.Int64(1)
		}
	case s.Contributions.NamePrefix != "":
		for _, subject := range req.GetNameSubjects() {
			resp.Names = append(resp.Names, fmt.Sprintf("%s-%02d-%d", s.Contributions.NamePrefix, req.GetSeed()%100, subject.GetIndex()+calls))
		}
	}
	return resp, nil
}
