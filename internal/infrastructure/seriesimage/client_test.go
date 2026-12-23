package seriesimage_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	backendseriesimagev1connect "buf.build/gen/go/liverty-music/schema/connectrpc/go/v2/liverty_music/rpc/backend/series_image/v1/series_imagev1connect"
	entityv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/entity/v1"
	backendseriesimagev1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/rpc/backend/series_image/v1"
	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/seriesimage"
)

// process answers as the series image process does.
type process struct {
	backendseriesimagev1connect.UnimplementedSeriesImageServiceHandler
	render func(context.Context, *backendseriesimagev1.RenderVariantRequest) ([]byte, error)
}

func (p process) RenderVariant(ctx context.Context, req *backendseriesimagev1.RenderVariantRequest) (*backendseriesimagev1.RenderVariantResponse, error) {
	file, err := p.render(ctx, req)
	if err != nil {
		return nil, err
	}
	return &backendseriesimagev1.RenderVariantResponse{File: &entityv1.SeriesImageVariantFile{Value: file}}, nil
}

// serve starts p and returns its base URL.
func serve(t *testing.T, p process) string {
	t.Helper()
	server := connect.NewServer()
	backendseriesimagev1connect.RegisterSeriesImageServiceHandler(server, p)
	mux := http.NewServeMux()
	connecthttp.Mount(mux, server)
	srv := httptest.NewUnstartedServer(mux)
	srv.Config.Protocols = new(http.Protocols)
	srv.Config.Protocols.SetUnencryptedHTTP2(true)
	srv.Start()
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestRenderer_RenderVariant(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("returns the file of the asked variant", func(t *testing.T) {
		t.Parallel()
		file := bytes.Repeat([]byte("x"), 6<<20) // above Connect's usual read limits
		url := serve(t, process{render: func(_ context.Context, req *backendseriesimagev1.RenderVariantRequest) ([]byte, error) {
			assert.Equal(t, "original", string(req.GetOriginal().GetValue()))
			assert.Equal(t, entityv1.SeriesImageVariant_SERIES_IMAGE_VARIANT_LARGE, req.GetVariant())
			return file, nil
		}})
		got, err := seriesimage.NewRenderer(url).RenderVariant(ctx, []byte("original"), entity.SeriesImageVariantLarge)
		require.NoError(t, err)
		assert.True(t, bytes.Equal(file, got))
	})

	for name, tt := range map[string]struct {
		answer error
		want   error
	}{
		"an original that is no usable image": {connect.NewError(connect.CodeInvalidArgument, "no image"), apperr.ErrInvalidArgument},
		"a process that is busy":              {connect.NewError(connect.CodeUnavailable, "busy"), apperr.ErrUnavailable},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			url := serve(t, process{render: func(context.Context, *backendseriesimagev1.RenderVariantRequest) ([]byte, error) {
				return nil, tt.answer
			}})
			_, err := seriesimage.NewRenderer(url).RenderVariant(ctx, []byte("x"), entity.SeriesImageVariantThumb)
			assert.ErrorIs(t, err, tt.want)
		})
	}

	t.Run("a stopped process can answer later", func(t *testing.T) {
		t.Parallel()
		stopped := httptest.NewServer(http.NotFoundHandler())
		stopped.Close()
		_, err := seriesimage.NewRenderer(stopped.URL).RenderVariant(ctx, []byte("x"), entity.SeriesImageVariantThumb)
		assert.ErrorIs(t, err, apperr.ErrUnavailable)
	})

	t.Run("a process that does not answer in time", func(t *testing.T) {
		t.Parallel()
		url := serve(t, process{render: func(ctx context.Context, _ *backendseriesimagev1.RenderVariantRequest) ([]byte, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}})
		ctx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
		defer cancel()
		_, err := seriesimage.NewRenderer(url).RenderVariant(ctx, []byte("x"), entity.SeriesImageVariantThumb)
		assert.ErrorIs(t, err, apperr.ErrDeadlineExceeded)
	})
}
