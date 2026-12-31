package client

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"pulsedesk/internal/protocol"
)

type FileEntryDTO struct {
	Name    string `json:"name"`
	Path    string `json:"path"`
	IsDir   bool   `json:"isDir"`
	Size    int64  `json:"size"`
	MtimeMs int64  `json:"mtimeMs"`
}

type activeUpload struct {
	tmpPath    string
	targetPath string
	file       *os.File
	hasher     hash.Hash
	total      int64
}

type PathJail struct {
	realRoot    string
	allowFullFs bool
	mu          sync.Mutex
	uploads     map[string]*activeUpload
}

func NewPathJail(rootDir string, allowFullFs bool) *PathJail {
	if rootDir == "" {
		if h, err := os.UserHomeDir(); err == nil && h != "" {
			rootDir = h
		} else {
			rootDir = "."
		}
	}
	abs, err := filepath.Abs(rootDir)
	if err != nil {
		abs = rootDir
	}
	realRoot := abs
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		realRoot = resolved
	}
	return &PathJail{
		realRoot:    realRoot,
		allowFullFs: allowFullFs,
		uploads:     make(map[string]*activeUpload),
	}
}

func (j *PathJail) RealRoot() string {
	return j.realRoot
}

func (j *PathJail) ResolveSafe(inputPath string) (string, error) {
	raw := strings.TrimSpace(inputPath)
	if raw == "" {
		raw = "."
	}
	if strings.ContainsRune(raw, 0) {
		return "", errors.New("路径包含非法空字节")
	}

	rootPrefix := j.realRoot
	if !strings.HasSuffix(rootPrefix, string(os.PathSeparator)) {
		rootPrefix += string(os.PathSeparator)
	}

	var candidate string
	if j.allowFullFs {
		if filepath.IsAbs(raw) {
			candidate = filepath.Clean(raw)
		} else {
			candidate = filepath.Clean(filepath.Join(j.realRoot, raw))
		}
		return candidate, nil
	}

	if raw == j.realRoot || strings.HasPrefix(raw, rootPrefix) {
		candidate = filepath.Clean(raw)
	} else {
		rel := strings.TrimLeft(raw, `/\`)
		if rel == "" {
			rel = "."
		}
		candidate = filepath.Clean(filepath.Join(j.realRoot, filepath.FromSlash(rel)))
	}

	probe := candidate
	var tail []string
	for {
		if _, err := os.Lstat(probe); err == nil {
			break
		}
		parent := filepath.Dir(probe)
		if parent == probe {
			break
		}
		tail = append([]string{filepath.Base(probe)}, tail...)
		probe = parent
	}
	realProbe := probe
	if r, err := filepath.EvalSymlinks(probe); err == nil {
		realProbe = r
	}
	parts := append([]string{realProbe}, tail...)
	finalPath := filepath.Clean(filepath.Join(parts...))

	if finalPath != j.realRoot && !strings.HasPrefix(finalPath, rootPrefix) {
		return "", errors.New("拒绝访问：路径超出受控根目录范围")
	}
	return finalPath, nil
}

func (j *PathJail) ToDisplayPath(fullPath string) string {
	if j.allowFullFs {
		return filepath.ToSlash(fullPath)
	}
	rel, err := filepath.Rel(j.realRoot, fullPath)
	if err != nil || rel == "." {
		return "/"
	}
	return "/" + filepath.ToSlash(rel)
}

func (j *PathJail) CleanupUploads() {
	j.mu.Lock()
	defer j.mu.Unlock()
	for id, u := range j.uploads {
		_ = u.file.Close()
		_ = os.Remove(u.tmpPath)
		delete(j.uploads, id)
	}
}

func (j *PathJail) HandleMessage(msg protocol.SessionEnvelope, send func(protocol.SessionEnvelope)) {
	sendErr := func(m string) {
		send(protocol.SessionEnvelope{Type: "fs.error", ReqID: msg.ReqID, Payload: map[string]any{"message": m}})
	}

	switch msg.Type {
	case "fs.list":
		target, err := j.ResolveSafe(protocol.PayloadString(msg.Payload, "path"))
		if err != nil {
			sendErr(err.Error())
			return
		}
		dirEntries, err := os.ReadDir(target)
		if err != nil {
			sendErr("无法读取目录: " + err.Error())
			return
		}
		var out []FileEntryDTO
		for _, de := range dirEntries {
			full := filepath.Join(target, de.Name())
			info, err := de.Info()
			if err != nil {
				continue
			}
			isDir := de.IsDir()
			var size int64
			if !isDir {
				size = info.Size()
			}
			out = append(out, FileEntryDTO{
				Name:    de.Name(),
				Path:    j.ToDisplayPath(full),
				IsDir:   isDir,
				Size:    size,
				MtimeMs: info.ModTime().UnixMilli(),
			})
		}
		sort.Slice(out, func(i, k int) bool {
			if out[i].IsDir != out[k].IsDir {
				return out[i].IsDir
			}
			return strings.ToLower(out[i].Name) < strings.ToLower(out[k].Name)
		})
		if out == nil {
			out = []FileEntryDTO{}
		}
		send(protocol.SessionEnvelope{
			Type:  "fs.list.res",
			ReqID: msg.ReqID,
			Payload: map[string]any{
				"path":    j.ToDisplayPath(target),
				"entries": out,
			},
		})

	case "fs.mkdir":
		target, err := j.ResolveSafe(protocol.PayloadString(msg.Payload, "path"))
		if err != nil {
			sendErr(err.Error())
			return
		}
		if err := os.MkdirAll(target, 0o755); err != nil {
			sendErr("创建目录失败: " + err.Error())
			return
		}
		send(protocol.SessionEnvelope{Type: "fs.op.res", ReqID: msg.ReqID, Payload: map[string]any{"ok": true, "path": j.ToDisplayPath(target)}})

	case "fs.rename":
		from, err := j.ResolveSafe(protocol.PayloadString(msg.Payload, "from"))
		if err != nil {
			sendErr(err.Error())
			return
		}
		to, err := j.ResolveSafe(protocol.PayloadString(msg.Payload, "to"))
		if err != nil {
			sendErr(err.Error())
			return
		}
		if err := os.Rename(from, to); err != nil {
			sendErr("重命名失败: " + err.Error())
			return
		}
		send(protocol.SessionEnvelope{Type: "fs.op.res", ReqID: msg.ReqID, Payload: map[string]any{"ok": true}})

	case "fs.delete":
		target, err := j.ResolveSafe(protocol.PayloadString(msg.Payload, "path"))
		if err != nil {
			sendErr(err.Error())
			return
		}
		if target == j.realRoot {
			sendErr("拒绝删除受控根目录")
			return
		}
		if err := os.RemoveAll(target); err != nil {
			sendErr("删除失败: " + err.Error())
			return
		}
		send(protocol.SessionEnvelope{Type: "fs.op.res", ReqID: msg.ReqID, Payload: map[string]any{"ok": true}})

	case "fs.download":
		target, err := j.ResolveSafe(protocol.PayloadString(msg.Payload, "path"))
		if err != nil {
			sendErr(err.Error())
			return
		}
		info, err := os.Stat(target)
		if err != nil || info.IsDir() {
			sendErr("文件不存在或为目录")
			return
		}
		if info.Size() > protocol.MaxFileBytes {
			sendErr("文件超过 50 MB 上限")
			return
		}
		f, err := os.Open(target)
		if err != nil {
			sendErr("打开文件失败: " + err.Error())
			return
		}
		defer f.Close()
		name := filepath.Base(target)
		h := sha256.New()
		buf := make([]byte, protocol.FileChunkBytes)
		idx := 0
		for {
			n, rerr := f.Read(buf)
			if n > 0 {
				h.Write(buf[:n])
				send(protocol.SessionEnvelope{
					Type:  "fs.downloadChunk",
					ReqID: msg.ReqID,
					Payload: map[string]any{
						"transferId": msg.ReqID,
						"name":       name,
						"size":       info.Size(),
						"index":      idx,
						"dataB64":    base64.StdEncoding.EncodeToString(buf[:n]),
					},
				})
				idx++
			}
			if rerr == io.EOF {
				break
			}
			if rerr != nil {
				sendErr("读取文件失败: " + rerr.Error())
				return
			}
		}
		send(protocol.SessionEnvelope{
			Type:  "fs.downloadEnd",
			ReqID: msg.ReqID,
			Payload: map[string]any{
				"transferId": msg.ReqID,
				"name":       name,
				"size":       info.Size(),
				"sha256":     hex.EncodeToString(h.Sum(nil)),
			},
		})

	case "fs.uploadStart":
		dir, err := j.ResolveSafe(protocol.PayloadString(msg.Payload, "dir"))
		if err != nil {
			sendErr(err.Error())
			return
		}
		rawName := protocol.PayloadString(msg.Payload, "name")
		safeName := filepath.Base(strings.ReplaceAll(rawName, "\\", "/"))
		if safeName == "" || safeName == "." || safeName == ".." {
			safeName = "upload.bin"
		}
		size := int64(protocol.PayloadFloat(msg.Payload, "size", 0))
		if size > protocol.MaxFileBytes {
			sendErr("文件超过 50 MB 上限")
			return
		}
		target, err := j.ResolveSafe(filepath.Join(dir, safeName))
		if err != nil {
			sendErr(err.Error())
			return
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			sendErr("创建父目录失败: " + err.Error())
			return
		}
		tmpName := fmt.Sprintf(".pulsedesk-up-%s.tmp", protocol.RandomHex(6))
		tmpPath := filepath.Join(filepath.Dir(target), tmpName)
		f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			sendErr("创建临时文件失败: " + err.Error())
			return
		}
		tid := protocol.PayloadString(msg.Payload, "transferId")
		if tid == "" {
			tid = msg.ReqID
		}
		j.mu.Lock()
		j.uploads[tid] = &activeUpload{
			tmpPath:    tmpPath,
			targetPath: target,
			file:       f,
			hasher:     sha256.New(),
		}
		j.mu.Unlock()
		send(protocol.SessionEnvelope{Type: "fs.uploadAck", ReqID: msg.ReqID, Payload: map[string]any{"transferId": tid, "ok": true}})

	case "fs.uploadChunk":
		tid := protocol.PayloadString(msg.Payload, "transferId")
		j.mu.Lock()
		u := j.uploads[tid]
		j.mu.Unlock()
		if u == nil {
			return
		}
		chunk, err := base64.StdEncoding.DecodeString(protocol.PayloadString(msg.Payload, "dataB64"))
		if err != nil {
			return
		}
		if u.total+int64(len(chunk)) > protocol.MaxFileBytes {
			j.mu.Lock()
			delete(j.uploads, tid)
			j.mu.Unlock()
			_ = u.file.Close()
			_ = os.Remove(u.tmpPath)
			sendErr("文件超过 50 MB 上限，已中止上传")
			return
		}
		if _, err := u.file.Write(chunk); err != nil {
			j.mu.Lock()
			delete(j.uploads, tid)
			j.mu.Unlock()
			_ = u.file.Close()
			_ = os.Remove(u.tmpPath)
			sendErr("写入上传数据失败: " + err.Error())
			return
		}
		u.hasher.Write(chunk)
		u.total += int64(len(chunk))

	case "fs.uploadEnd":
		tid := protocol.PayloadString(msg.Payload, "transferId")
		j.mu.Lock()
		u := j.uploads[tid]
		delete(j.uploads, tid)
		j.mu.Unlock()
		if u == nil {
			sendErr("上传会话不存在")
			return
		}
		_ = u.file.Close()
		actual := hex.EncodeToString(u.hasher.Sum(nil))
		expected := strings.ToLower(protocol.PayloadString(msg.Payload, "sha256"))
		if expected != "" && actual != expected {
			_ = os.Remove(u.tmpPath)
			sendErr("SHA-256 校验不一致，已丢弃文件")
			return
		}
		if err := os.Rename(u.tmpPath, u.targetPath); err != nil {
			_ = os.Remove(u.tmpPath)
			sendErr("提交上传文件失败: " + err.Error())
			return
		}
		send(protocol.SessionEnvelope{
			Type:  "fs.uploadDone",
			ReqID: msg.ReqID,
			Payload: map[string]any{
				"transferId": tid,
				"ok":         true,
				"path":       j.ToDisplayPath(u.targetPath),
				"sha256":     actual,
			},
		})
	}
}
