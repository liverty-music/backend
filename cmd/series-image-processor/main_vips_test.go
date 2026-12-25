//go:build vips

package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/png"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

	backendseriesimagev1connect "buf.build/gen/go/liverty-music/schema/connectrpc/go/v2/liverty_music/rpc/backend/series_image/v1/series_imagev1connect"
	entityv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/entity/v1"
	backendseriesimagev1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/rpc/backend/series_image/v1"
	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	_ "golang.org/x/image/webp" // Register the WebP decoder to read the variants.
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health/grpc_health_v1"

	"github.com/liverty-music/backend/internal/adapter/event"
	"github.com/liverty-music/backend/internal/di"
	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/testutil"
	"github.com/liverty-music/backend/pkg/config"
)

const (
	thumb = entityv1.SeriesImageVariant_SERIES_IMAGE_VARIANT_THUMB
	large = entityv1.SeriesImageVariant_SERIES_IMAGE_VARIANT_LARGE

	// maxOriginalBytes is the greatest original the schema accepts.
	maxOriginalBytes = 10 << 20
)

// TestSeriesImageProcess starts the process as its container does, with the
// environment as its only input, and calls it over the network.
//
// @spec components/infrastructure/backend/process/goroutine-leak-detection "Profile of a healthy process"
func TestSeriesImageProcess(t *testing.T) {
	workerPort, healthPort := freePort(t), freePort(t)
	t.Setenv("ENVIRONMENT", "local")
	t.Setenv("SERVER_HOST", "127.0.0.1")
	t.Setenv("SERIES_IMAGE_WORKFLOW_WORKER_PORT", strconv.Itoa(workerPort))
	t.Setenv("HEALTH_PORT", strconv.Itoa(healthPort))
	debugPort := testutil.SetDebugPort(t)

	ctx, stop := context.WithCancel(context.Background())
	ended := make(chan error, 1)
	go func() { ended <- run(ctx, di.NewBootstrapLogger()) }()
	t.Cleanup(func() {
		stop()
		select {
		case err := <-ended:
			assert.NoError(t, err, "a stop is not a failure")
		case <-time.After(30 * time.Second):
			t.Error("the process did not stop")
		}
	})

	conn, err := grpc.NewClient(net.JoinHostPort("127.0.0.1", strconv.Itoa(healthPort)), grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	probe := grpc_health_v1.NewHealthClient(conn)
	for _, service := range []string{"", "liveness"} {
		require.EventuallyWithT(t, func(c *assert.CollectT) {
			resp, err := probe.Check(ctx, &grpc_health_v1.HealthCheckRequest{Service: service})
			require.NoError(c, err)
			assert.Equal(c, grpc_health_v1.HealthCheckResponse_SERVING, resp.GetStatus())
		}, 20*time.Second, 100*time.Millisecond, "health service %q", service)
	}
	testutil.RequireNoGoroutineLeak(t, debugPort)

	p := new(http.Protocols)
	p.SetUnencryptedHTTP2(true)
	client := backendseriesimagev1connect.NewSeriesImageServiceClient(connect.NewClient(connecthttp.NewTransport(
		&http.Client{Transport: &http.Transport{Protocols: p}}, fmt.Sprintf("http://127.0.0.1:%d", workerPort),
	)))
	render := func(original []byte, variant entityv1.SeriesImageVariant) ([]byte, error) {
		callCtx, cancel := context.WithTimeout(ctx, 50*time.Second)
		defer cancel()
		resp, err := client.RenderVariant(callCtx, &backendseriesimagev1.RenderVariantRequest{
			Original: &entityv1.SeriesImageOriginal{Value: original},
			Variant:  variant,
		})
		return resp.GetFile().GetValue(), err
	}
	assertVariant := func(t *testing.T, file []byte, width, height int) {
		t.Helper()
		cfg, format, err := image.DecodeConfig(bytes.NewReader(file))
		require.NoError(t, err)
		assert.Equal(t, "webp", format)
		assert.Equal(t, [2]int{width, height}, [2]int{cfg.Width, cfg.Height})
		assert.NotContains(t, string(file[:min(len(file), 64)]), "VP8X", "the extended header, which every metadata chunk needs")
	}

	jpegPhoto := readPhoto(t, "valid_photo_4000x3000.jpg")
	webpPhoto := readPhoto(t, "valid_photo_4000x3000.webp")
	noise := pngOf(t, 1000, 800)

	for name, original := range map[string][]byte{
		// @spec components/usecase/series-image/process "Valid photo"
		"a JPEG photo": jpegPhoto,
		// @spec components/usecase/series-image/process "WebP original"
		"a WebP photo": webpPhoto,
	} {
		t.Run(name+" becomes a thumb and a large variant without metadata", func(t *testing.T) {
			file, err := render(original, thumb)
			require.NoError(t, err)
			assertVariant(t, file, 800, 600)
			file, err = render(original, large)
			require.NoError(t, err)
			assertVariant(t, file, 1920, 1440)
		})
	}

	t.Run("a narrower original is not enlarged", func(t *testing.T) {
		file, err := render(noise, large)
		require.NoError(t, err)
		assertVariant(t, file, 1000, 800)
	})

	bomb := withPNGSize(noise, 10000, 10000)
	for name, original := range map[string][]byte{
		// @spec components/usecase/series-image/process "Decompression bomb"
		"an image that declares 10000x10000 pixels": bomb,
		"an SVG":                                 []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="10" height="10"/>`),
		"a file that is no image":                []byte("not an image"),
		"a PNG cut off after half of its pixels": noise[:len(noise)/2],
		"a JPEG cut off after half of its data":  jpegPhoto[:len(jpegPhoto)/2],
		"a WebP cut off after half of its data":  webpPhoto[:len(webpPhoto)/2],
		"no bytes":                               nil,
	} {
		t.Run(name+" is refused for good", func(t *testing.T) {
			for _, variant := range []entityv1.SeriesImageVariant{thumb, large} {
				file, err := render(original, variant)
				assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err), "%v", err)
				assert.Empty(t, file)
			}
		})
	}

	t.Run("no variant is refused", func(t *testing.T) {
		_, err := render(noise, entityv1.SeriesImageVariant_SERIES_IMAGE_VARIANT_UNSPECIFIED)
		assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err), "%v", err)
	})

	// A decoder ignores bytes after the image, so padding makes an original of
	// an exact size.
	t.Run("an original of 10 MiB is read, a larger request is not", func(t *testing.T) {
		file, err := render(append(bytes.Clone(noise), make([]byte, maxOriginalBytes-len(noise))...), thumb)
		require.NoError(t, err)
		assertVariant(t, file, 800, 640)

		_, err = render(make([]byte, maxOriginalBytes+1), thumb)
		assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err), "the schema refuses one byte more: %v", err)
		_, err = render(make([]byte, di.SeriesImageProcessorReadMaxBytes), thumb)
		assert.Equal(t, connect.CodeResourceExhausted, connect.CodeOf(err), "the process does not read it: %v", err)
	})
}

// decodingTimes notes when each call of the renderer it wraps ran.
type decodingTimes struct {
	entity.SeriesImageRenderer
	mu    sync.Mutex
	calls []decodingTime
}

type decodingTime struct{ start, end time.Time }

func (d *decodingTimes) RenderVariant(ctx context.Context, original []byte, variant entity.SeriesImageVariant) ([]byte, error) {
	call := decodingTime{start: time.Now()}
	file, err := d.SeriesImageRenderer.RenderVariant(ctx, original, variant)
	call.end = time.Now()
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls = append(d.calls, call)
	return file, err
}

// @spec components/infrastructure/backend/process/series-image-isolation "Two images at once"
func TestSeriesImageProcess_TwoImagesAtOnce(t *testing.T) {
	logger := di.NewBootstrapLogger()
	renderer, err := event.NewSeriesImageRenderer(logger)
	require.NoError(t, err)
	times := &decodingTimes{SeriesImageRenderer: renderer}
	app := di.NewSeriesImageProcessorApp(&config.SeriesImageProcessorConfig{
		Listeners: config.SeriesImageProcessorListeners{HandlerTimeout: time.Minute},
	}, times, logger)
	srv := httptest.NewServer(app.WorkflowWorkerServer.Handler())
	t.Cleanup(srv.Close)
	client := backendseriesimagev1connect.NewSeriesImageServiceClient(connect.NewClient(connecthttp.NewTransport(srv.Client(), srv.URL)))

	var wg sync.WaitGroup
	for _, name := range []string{"valid_photo_4000x3000.jpg", "valid_photo_4000x3000.webp"} {
		original := readPhoto(t, name)
		wg.Go(func() {
			resp, err := client.RenderVariant(t.Context(), &backendseriesimagev1.RenderVariantRequest{
				Original: &entityv1.SeriesImageOriginal{Value: original},
				Variant:  large,
			})
			assert.NoError(t, err)
			assert.NotEmpty(t, resp.GetFile().GetValue())
		})
	}
	wg.Wait()

	require.Len(t, times.calls, 2) // in the order they ended
	assert.False(t, times.calls[1].start.Before(times.calls[0].end), "the second image is decoded after the first")
}

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() { _ = ln.Close() }()
	return ln.Addr().(*net.TCPAddr).Port
}

func readPhoto(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile("../../internal/adapter/event/testdata/" + name)
	require.NoError(t, err)
	return data
}

// pngOf returns a PNG whose pixels do not compress well, so that half of the
// file is about half of the image.
func pngOf(t *testing.T, width, height int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, width, height))
	seed := uint32(1)
	for y := range height {
		for x := range width {
			seed = seed*1664525 + 1013904223
			img.SetNRGBA(x, y, color.NRGBA{R: uint8(seed >> 24), G: uint8(seed >> 16), B: uint8(seed >> 8), A: 255})
		}
	}
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, img))
	return buf.Bytes()
}

// withPNGSize returns a copy of the PNG file that declares another size. A PNG
// starts with an 8-byte signature and the IHDR chunk: its length (4 bytes), its
// type (4), its 13 bytes of data, which start with width and height, and the
// checksum of type and data.
func withPNGSize(file []byte, width, height uint32) []byte {
	file = bytes.Clone(file)
	binary.BigEndian.PutUint32(file[16:], width)
	binary.BigEndian.PutUint32(file[20:], height)
	binary.BigEndian.PutUint32(file[29:], crc32.ChecksumIEEE(file[12:29]))
	return file
}
