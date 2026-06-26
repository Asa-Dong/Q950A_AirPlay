package airplay

import (
	"fmt"

	"q950a-airplay-output/internal/airplay/protocol/rtsp"
)

func requireRTSP(step string, resp *rtsp.Response) error {
	if resp == nil {
		return fmt.Errorf("%s: nil RTSP response", step)
	}
	if resp.StatusCode >= 400 {
		return fmt.Errorf("%s rejected with %d %s; content-type=%s body_bytes=%d",
			step,
			resp.StatusCode,
			resp.Status,
			resp.Headers.Get("Content-Type"),
			len(resp.Body),
		)
	}
	return nil
}
