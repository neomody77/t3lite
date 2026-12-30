package host

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"sync"
)

const minJSONGzipBytes = 1024

var (
	jsonGzipPool = sync.Pool{
		New: func() any {
			w, _ := gzip.NewWriterLevel(io.Discard, gzip.BestSpeed)
			return w
		},
	}
	jsonBufPool = sync.Pool{
		New: func() any {
			return new(bytes.Buffer)
		},
	}
)

func writeJSONResponse(w http.ResponseWriter, r *http.Request, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	raw, err := json.Marshal(value)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	if r != nil && acceptsGzip(r.Header.Get("Accept-Encoding")) && len(raw) >= minJSONGzipBytes {
		buf := jsonBufPool.Get().(*bytes.Buffer)
		buf.Reset()
		gz := jsonGzipPool.Get().(*gzip.Writer)
		gz.Reset(buf)
		_, wErr := gz.Write(raw)
		cErr := gz.Close()
		jsonGzipPool.Put(gz)
		if wErr == nil && cErr == nil && buf.Len() > 0 && buf.Len() < len(raw) {
			compressed := buf.Bytes()
			w.Header().Add("Vary", "Accept-Encoding")
			w.Header().Set("Content-Encoding", "gzip")
			w.Header().Set("Content-Length", strconv.Itoa(len(compressed)))
			w.WriteHeader(status)
			_, _ = w.Write(compressed)
			jsonBufPool.Put(buf)
			return
		}
		jsonBufPool.Put(buf)
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(raw)))
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}
