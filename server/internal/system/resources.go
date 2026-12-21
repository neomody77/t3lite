package system

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
)

const sampleIntervalMs = 5000
const retainedDuration = 24 * time.Hour

type processObservation struct {
	first, last time.Time
	peakRSS     float64
}

type resourceSample struct {
	at               time.Time
	processes        []Object
	scanned          int
	collectionMicros int64
	peakRSS          float64
	err              error
}

func number(v any) float64 {
	switch x := v.(type) {
	case int:
		return float64(x)
	case int64:
		return float64(x)
	case uint64:
		return float64(x)
	case float64:
		return x
	}
	return 0
}
func integer(v string) (int64, error) { return strconv.ParseInt(strings.TrimSpace(v), 10, 64) }
func durationSeconds(v string) (float64, error) {
	days := float64(0)
	if i := strings.IndexByte(v, '-'); i >= 0 {
		d, e := strconv.ParseFloat(v[:i], 64)
		if e != nil {
			return 0, e
		}
		days = d
		v = v[i+1:]
	}
	parts := strings.Split(v, ":")
	if len(parts) < 2 || len(parts) > 3 {
		return 0, errors.New("invalid process duration")
	}
	total := days * 86400
	factor := float64(1)
	for i := len(parts) - 1; i >= 0; i-- {
		x, e := strconv.ParseFloat(parts[i], 64)
		if e != nil || x < 0 {
			return 0, errors.New("invalid process duration")
		}
		total += factor * x
		factor *= 60
	}
	return total, nil
}

func (s *Service) collect(ctx context.Context) (sample resourceSample) {
	sample = resourceSample{at: time.Now(), processes: []Object{}}
	defer func() { sample.collectionMicros = time.Since(sample.at).Microseconds() }()
	raw, e := s.config.Command(ctx, "ps", "-axo", "pid=,ppid=,pgid=,stat=,%cpu=,rss=,vsz=,etime=,time=,lstart=,comm=")
	if e != nil {
		sample.err = fmt.Errorf("process observation failed: %w", e)
		return sample
	}
	rows := map[int]Object{}
	parents := map[int][]int{}
	scan := bufio.NewScanner(strings.NewReader(string(raw)))
	scan.Buffer(make([]byte, 4096), 1024*1024)
	for scan.Scan() {
		f := strings.Fields(scan.Text())
		if len(f) < 15 {
			continue
		}
		nums := make([]int64, 5)
		valid := true
		for i, j := range []int{0, 1, 2, 5, 6} {
			v, e := integer(f[j])
			if e != nil || v < 0 {
				valid = false
				break
			}
			nums[i] = v
		}
		if !valid || nums[0] <= 0 {
			continue
		}
		cpu, e := strconv.ParseFloat(f[4], 64)
		if e != nil || cpu < 0 {
			continue
		}
		elapsed, e := durationSeconds(f[7])
		if e != nil {
			continue
		}
		cpuSeconds, e := durationSeconds(f[8])
		if e != nil {
			continue
		}
		pid := int(nums[0])
		ppid := int(nums[1])
		started, e := time.ParseInLocation("Mon Jan _2 15:04:05 2006", strings.Join(f[9:14], " "), time.Local)
		if e != nil || started.UnixMilli() < 0 {
			continue
		}
		start := started.UnixMilli()
		rows[pid] = Object{"pid": pid, "ppid": ppid, "pgid": some(nums[2]), "status": f[3], "cpuPercent": cpu, "rssBytes": nums[3] * 1024, "virtualBytes": nums[4] * 1024, "elapsed": f[7], "runTimeMs": int64(elapsed * 1000), "cpuTimeMs": int64(cpuSeconds * 1000), "command": strings.Join(f[14:], " "), "startTimeMs": start}
		parents[ppid] = append(parents[ppid], pid)
	}
	if scan.Err() != nil {
		sample.err = scan.Err()
		return sample
	}
	sample.scanned = len(rows)
	if rows[os.Getpid()] == nil {
		sample.err = errors.New("process observer did not report this server's PID")
		return sample
	}
	visited := map[int]bool{}
	var visit func(int, int)
	visit = func(pid, depth int) {
		if visited[pid] || rows[pid] == nil {
			return
		}
		visited[pid] = true
		r := rows[pid]
		r["depth"] = depth
		children := parents[pid]
		sort.Ints(children)
		ids := []int{}
		for _, p := range children {
			if !visited[p] && p != pid {
				ids = append(ids, p)
			}
		}
		r["childPids"] = ids
		sample.processes = append(sample.processes, r)
		for _, p := range ids {
			visit(p, depth+1)
		}
	}
	visit(os.Getpid(), 0)
	return sample
}
func (s *Service) record(sample resourceSample) resourceSample {
	s.mu.Lock()
	defer s.mu.Unlock()
	cutoff := sample.at.Add(-retainedDuration)
	if s.observedProcesses == nil {
		s.observedProcesses = map[string]processObservation{}
	}
	for key, observation := range s.observedProcesses {
		if observation.last.Before(cutoff) {
			delete(s.observedProcesses, key)
		}
	}
	rss := float64(0)
	for _, r := range sample.processes {
		key := fmt.Sprintf("%d:%d", int(number(r["pid"])), int64(number(r["startTimeMs"])))
		observation := s.observedProcesses[key]
		if observation.first.IsZero() || sample.at.Before(observation.first) {
			observation.first = sample.at
		}
		if sample.at.After(observation.last) {
			observation.last = sample.at
		}
		observation.peakRSS = max(observation.peakRSS, number(r["rssBytes"]))
		s.observedProcesses[key] = observation
		r["firstSeenAt"] = observation.first.UTC().Format(time.RFC3339Nano)
		r["lastSeenAt"] = observation.last.UTC().Format(time.RFC3339Nano)
		r["peakRssBytes"] = observation.peakRSS
		rss += number(r["rssBytes"])
	}
	s.peakRSS = max(s.peakRSS, rss)
	sample.peakRSS = s.peakRSS
	i := 0
	for i < len(s.samples) && s.samples[i].at.Before(cutoff) {
		i++
	}
	s.samples = append(s.samples[i:], sample)
	if len(s.samples) > 1 && s.samples[len(s.samples)-2].at.After(sample.at) {
		sort.Slice(s.samples, func(i, j int) bool { return s.samples[i].at.Before(s.samples[j].at) })
	}
	if len(s.samples) > 20000 {
		s.samples = s.samples[len(s.samples)-20000:]
	}
	return sample
}
func (s *Service) processDiagnostics(ctx context.Context) Object {
	sample := s.collect(ctx)
	sample = s.record(sample)
	rss, cpu := float64(0), float64(0)
	processes := []Object{}
	for _, r := range sample.processes {
		v := copyObject(r)
		delete(v, "virtualBytes")
		delete(v, "runTimeMs")
		delete(v, "cpuTimeMs")
		delete(v, "firstSeenAt")
		delete(v, "lastSeenAt")
		delete(v, "peakRssBytes")
		processes = append(processes, v)
		rss += number(r["rssBytes"])
		cpu += number(r["cpuPercent"])
	}
	failure := none()
	if sample.err != nil {
		failure = some(Object{"message": sample.err.Error()})
	}
	return Object{"serverPid": os.Getpid(), "readAt": sample.at.UTC().Format(time.RFC3339Nano), "processCount": len(processes), "totalRssBytes": rss, "totalCpuPercent": cpu, "processes": processes, "error": failure}
}
func (s *Service) hostResources(ctx context.Context) (Object, error) {
	var total, available int64
	switch runtime.GOOS {
	case "linux":
		b, e := os.ReadFile("/proc/meminfo")
		if e != nil {
			return nil, e
		}
		for _, line := range strings.Split(string(b), "\n") {
			f := strings.Fields(line)
			if len(f) < 2 {
				continue
			}
			n, e := integer(f[1])
			if e != nil {
				return nil, e
			}
			switch f[0] {
			case "MemTotal:":
				total = n * 1024
			case "MemAvailable:":
				available = n * 1024
			}
		}
	case "darwin":
		b, e := s.config.Command(ctx, "sysctl", "-n", "hw.memsize")
		if e != nil {
			return nil, fmt.Errorf("host memory observation: %w", e)
		}
		total, e = integer(string(b))
		if e != nil {
			return nil, e
		}
		b, e = s.config.Command(ctx, "vm_stat")
		if e != nil {
			return nil, e
		}
		pageSize := int64(0)
		for _, line := range strings.Split(string(b), "\n") {
			if strings.Contains(line, "page size of ") {
				f := strings.Fields(line)
				for i, v := range f {
					if v == "of" && i+1 < len(f) {
						pageSize, _ = integer(f[i+1])
					}
				}
			}
			for _, name := range []string{"Pages free:", "Pages inactive:", "Pages speculative:"} {
				if strings.HasPrefix(line, name) {
					n, e := integer(strings.TrimSuffix(strings.TrimSpace(strings.TrimPrefix(line, name)), "."))
					if e != nil {
						return nil, e
					}
					available += n
				}
			}
		}
		if pageSize <= 0 {
			return nil, errors.New("vm_stat did not report page size")
		}
		available *= pageSize
	default:
		return nil, fmt.Errorf("host memory observation is not implemented for %s", runtime.GOOS)
	}
	if total <= 0 || available < 0 || available > total {
		return nil, errors.New("invalid host memory observation")
	}
	return Object{"sampledAt": time.Now().UnixMilli(), "cpuUtilization": nil, "cpuCount": runtime.NumCPU(), "availableMemoryBytes": available, "totalMemoryBytes": total}, nil
}
func aggregate(processes []Object) Object {
	a := Object{"processCount": len(processes), "currentCpuPercent": float64(0), "cpuTimeMs": float64(0), "currentRssBytes": float64(0), "peakRssBytes": float64(0), "ioReadBytes": 0, "ioWriteBytes": 0, "ioReadBytesPerSecond": 0, "ioWriteBytesPerSecond": 0, "processStarts": 0, "processExits": 0}
	for _, r := range processes {
		a["currentCpuPercent"] = number(a["currentCpuPercent"]) + number(r["cpuPercent"])
		a["cpuTimeMs"] = number(a["cpuTimeMs"]) + number(r["cpuTimeMs"])
		a["currentRssBytes"] = number(a["currentRssBytes"]) + number(r["rssBytes"])
	}
	a["peakRssBytes"] = a["currentRssBytes"]
	return a
}
func health(sample resourceSample) Object {
	status := "degraded"
	detail := "Native I/O, desktop telemetry, and subsecond process start timestamps are unavailable; CPU, memory, and start timestamps at second precision are observed with ps."
	if sample.err != nil {
		status = "unavailable"
		detail = sample.err.Error()
	}
	sampledAt := none()
	if sample.err == nil {
		sampledAt = some(sample.at.UTC().Format(time.RFC3339Nano))
	}
	return Object{"native": Object{"status": status, "lastSampleAt": sampledAt, "lastError": some(detail)}, "desktop": Object{"status": "unavailable", "lastSampleAt": none(), "lastError": some("This Go server has no desktop telemetry channel.")}, "sidecarVersion": none(), "sidecarPid": none(), "restartCount": 0, "collectionDurationMicros": sample.collectionMicros, "scannedProcessCount": sample.scanned, "retainedProcessCount": len(sample.processes), "inaccessibleProcessCount": 0}
}
func (s *Service) telemetry(ctx context.Context) Object {
	sample := s.collect(ctx)
	sample = s.record(sample)
	at := sample.at.UTC().Format(time.RFC3339Nano)
	processes := []Object{}
	for _, r := range sample.processes {
		category := "server-child"
		if number(r["pid"]) == float64(os.Getpid()) {
			category = "server"
		}
		v := Object{"identity": Object{"pid": r["pid"], "startTimeMs": r["startTimeMs"]}, "ppid": r["ppid"], "childPids": r["childPids"], "depth": r["depth"], "name": filepathBase(text(r["command"])), "command": r["command"], "status": r["status"], "category": category, "cpuPercent": r["cpuPercent"], "cpuTimeMs": r["cpuTimeMs"], "residentBytes": r["rssBytes"], "peakResidentBytes": r["peakRssBytes"], "virtualBytes": r["virtualBytes"], "ioReadBytes": 0, "ioWriteBytes": 0, "ioReadBytesPerSecond": 0, "ioWriteBytesPerSecond": 0, "ioSemantics": "unavailable", "runTimeMs": r["runTimeMs"], "firstSeenAt": r["firstSeenAt"], "lastSeenAt": r["lastSeenAt"]}
		processes = append(processes, v)
	}
	a := aggregate(sample.processes)
	a["peakRssBytes"] = sample.peakRSS
	return Object{"readAt": at, "sampleIntervalMs": sampleIntervalMs, "processes": processes, "groups": Object{"backend": a, "electron": aggregate(nil), "monitor": aggregate(nil), "allT3": copyObject(a)}, "power": Object{"source": "unknown", "idle": "unknown", "idleSeconds": nil, "locked": "unknown", "suspended": false, "onBattery": "unknown", "lowPowerMode": "unknown", "thermalState": "unknown", "stale": true, "updatedAt": at}, "speedLimitPercent": none(), "attribution": Object{"readAt": at, "entries": []any{}}, "health": health(sample)}
}
func filepathBase(s string) string { parts := strings.Split(s, "/"); return parts[len(parts)-1] }
func historyParams(p Object) (int64, int64, error) {
	w, b := number(p["windowMs"]), number(p["bucketMs"])
	if _, ok := p["windowMs"]; !ok {
		return 0, 0, errors.New("windowMs is required")
	}
	if _, ok := p["bucketMs"]; !ok {
		return 0, 0, errors.New("bucketMs is required")
	}
	if w < 0 || b < 0 || w > float64(retainedDuration.Milliseconds()) || b > float64(retainedDuration.Milliseconds()) || w != float64(int64(w)) || b != float64(int64(b)) {
		return 0, 0, errors.New("history windowMs and bucketMs must be nonnegative integer milliseconds within 24 hours")
	}
	if b == 0 {
		b = sampleIntervalMs
	}
	return int64(w), int64(b), nil
}
func (s *Service) historySamples(ctx context.Context, window int64) (resourceSample, []resourceSample) {
	latest := s.collect(ctx)
	latest = s.record(latest)
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []resourceSample{}
	cut := latest.at.Add(-time.Duration(window) * time.Millisecond)
	for _, sample := range s.samples {
		if !sample.at.Before(cut) && sample.err == nil {
			out = append(out, sample)
		}
	}
	return latest, out
}
func (s *Service) processHistory(ctx context.Context, p Object) (Object, error) {
	window, bucket, e := historyParams(p)
	if e != nil {
		return nil, e
	}
	latest, samples := s.historySamples(ctx, window)
	buckets, top := summarize(samples, bucket, false)
	total := float64(0)
	for _, v := range top {
		total += number(v["cpuSecondsApprox"])
	}
	failure := none()
	if latest.err != nil {
		failure = some(Object{"failureTag": "ProcessDiagnosticsQueryFailedError", "message": latest.err.Error()})
	}
	return Object{"readAt": latest.at.UTC().Format(time.RFC3339Nano), "windowMs": window, "bucketMs": bucket, "sampleIntervalMs": sampleIntervalMs, "retainedSampleCount": len(samples), "totalCpuSecondsApprox": total, "buckets": buckets, "topProcesses": top, "error": failure}, nil
}
func (s *Service) resourceHistory(ctx context.Context, p Object) (Object, error) {
	window, bucket, e := historyParams(p)
	if e != nil {
		return nil, e
	}
	latest, samples := s.historySamples(ctx, window)
	buckets, top := summarize(samples, bucket, true)
	return Object{"readAt": latest.at.UTC().Format(time.RFC3339Nano), "windowMs": window, "bucketMs": bucket, "sampleIntervalMs": sampleIntervalMs, "retainedSampleCount": len(samples), "buckets": buckets, "topProcesses": top, "health": health(latest)}, nil
}
func summarize(samples []resourceSample, bucketMs int64, telemetry bool) ([]Object, []Object) {
	type bucket struct {
		start                       int64
		count                       int
		cpu, maxCPU, rss, processes float64
	}
	buckets := map[int64]*bucket{}
	processes := map[string]Object{}
	firstCPU := map[string]float64{}
	for _, sample := range samples {
		key := sample.at.UnixMilli() / bucketMs * bucketMs
		b := buckets[key]
		if b == nil {
			b = &bucket{start: key}
			buckets[key] = b
		}
		a := aggregate(sample.processes)
		b.count++
		cpu := number(a["currentCpuPercent"])
		b.cpu += cpu
		b.maxCPU = max(b.maxCPU, cpu)
		b.rss = max(b.rss, number(a["currentRssBytes"]))
		b.processes = max(b.processes, float64(len(sample.processes)))
		for _, r := range sample.processes {
			pid := int(number(r["pid"]))
			identity := fmt.Sprintf("%d:%d", pid, int64(number(r["startTimeMs"])))
			v := processes[identity]
			at := sample.at.UTC().Format(time.RFC3339Nano)
			if v == nil {
				v = Object{"processKey": fmt.Sprintf("%d:%d", pid, int64(number(r["startTimeMs"]))), "pid": pid, "ppid": r["ppid"], "command": r["command"], "depth": r["depth"], "isServerRoot": pid == os.Getpid(), "firstSeenAt": at, "lastSeenAt": at, "currentCpuPercent": 0, "avgCpuPercent": 0, "maxCpuPercent": 0, "cpuSecondsApprox": 0, "currentRssBytes": 0, "maxRssBytes": 0, "sampleCount": 0, "identity": Object{"pid": pid, "startTimeMs": r["startTimeMs"]}, "cpuTimeMs": 0}
				processes[identity] = v
				firstCPU[identity] = number(r["cpuTimeMs"])
			}
			v["lastSeenAt"] = at
			v["currentCpuPercent"] = r["cpuPercent"]
			v["avgCpuPercent"] = number(v["avgCpuPercent"]) + number(r["cpuPercent"])
			v["maxCpuPercent"] = max(number(v["maxCpuPercent"]), number(r["cpuPercent"]))
			v["cpuTimeMs"] = r["cpuTimeMs"]
			v["cpuSecondsApprox"] = max(0, (number(r["cpuTimeMs"])-firstCPU[identity])/1000)
			v["currentRssBytes"] = r["rssBytes"]
			v["maxRssBytes"] = max(number(v["maxRssBytes"]), number(r["rssBytes"]))
			v["sampleCount"] = number(v["sampleCount"]) + 1
		}
	}
	resultBuckets := []Object{}
	keys := []int64{}
	for k := range buckets {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	for _, k := range keys {
		b := buckets[k]
		v := Object{"startedAt": time.UnixMilli(k).UTC().Format(time.RFC3339Nano), "endedAt": time.UnixMilli(k + bucketMs).UTC().Format(time.RFC3339Nano), "avgCpuPercent": b.cpu / float64(b.count), "maxCpuPercent": b.maxCPU, "maxRssBytes": b.rss, "maxProcessCount": b.processes}
		if telemetry {
			v["ioReadBytes"] = 0
			v["ioWriteBytes"] = 0
		}
		resultBuckets = append(resultBuckets, v)
	}
	top := []Object{}
	for _, v := range processes {
		pid := int(number(v["pid"]))
		v["avgCpuPercent"] = number(v["avgCpuPercent"]) / number(v["sampleCount"])
		if telemetry {
			category := "server-child"
			if pid == os.Getpid() {
				category = "server"
			}
			v["category"] = category
			v["name"] = filepathBase(text(v["command"]))
			v["peakRssBytes"] = v["maxRssBytes"]
			v["ioReadBytes"] = 0
			v["ioWriteBytes"] = 0
			v["ioSemantics"] = "unavailable"
			for _, k := range []string{"processKey", "pid", "isServerRoot", "cpuSecondsApprox", "maxRssBytes"} {
				delete(v, k)
			}
		} else {
			delete(v, "identity")
			delete(v, "cpuTimeMs")
		}
		top = append(top, v)
	}
	sort.Slice(top, func(i, j int) bool { return number(top[i]["maxCpuPercent"]) > number(top[j]["maxCpuPercent"]) })
	return resultBuckets, top
}
