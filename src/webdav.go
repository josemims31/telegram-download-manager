package main

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"
	"time"
)

type davVolume struct {
	root   *url.URL
	config Destination
}

var davHTTP = &http.Client{
	Transport: &http.Transport{
		DialContext:         (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout: 10 * time.Second, ResponseHeaderTimeout: 60 * time.Second,
		IdleConnTimeout: 45 * time.Second, DisableCompression: true,
	},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func makeDAV(cfg Destination) (*davVolume, error) {
	u, err := url.Parse(cfg.Path)
	if err != nil {
		return nil, err
	}
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawPath = ""
	return &davVolume{u, cfg}, nil
}

func (d *davVolume) Close() error { return nil }
func (d *davVolume) address(name string) string {
	u := *d.root
	u.Path = path.Join(u.Path, "/", name)
	if name == "" && !strings.HasSuffix(u.Path, "/") {
		u.Path += "/"
	}
	return u.String()
}

func (d *davVolume) request(ctx context.Context, method, name string, body io.Reader, size int64, headers map[string]string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, d.address(name), body)
	if err != nil {
		return nil, err
	}
	if d.config.Username != "" {
		req.SetBasicAuth(d.config.Username, d.config.Password)
	}
	if size >= 0 {
		req.ContentLength = size
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	res, err := davHTTP.Do(req)
	if err != nil {
		return nil, errors.New("WebDAV 连接失败")
	}
	if res.StatusCode >= 200 && res.StatusCode < 300 {
		return res, nil
	}
	res.Body.Close()
	switch res.StatusCode {
	case 401, 403:
		return nil, os.ErrPermission
	case 404, 410:
		return nil, os.ErrNotExist
	case 412:
		return nil, os.ErrExist
	default:
		return nil, fmt.Errorf("WebDAV %s 返回 HTTP %d", method, res.StatusCode)
	}
}

type davResponse struct {
	Href     string `xml:"href"`
	PropStat []struct {
		Status string `xml:"status"`
		Prop   struct {
			ResourceType struct {
				Collection *struct{} `xml:"collection"`
			} `xml:"resourcetype"`
			Size     string `xml:"getcontentlength"`
			Modified string `xml:"getlastmodified"`
		} `xml:"prop"`
	} `xml:"propstat"`
}

func (d *davVolume) properties(ctx context.Context, name, depth string) ([]davResponse, error) {
	body := strings.NewReader(`<?xml version="1.0" encoding="utf-8"?><propfind xmlns="DAV:"><prop><resourcetype/><getcontentlength/><getlastmodified/></prop></propfind>`)
	res, err := d.request(ctx, "PROPFIND", name, body, int64(body.Len()), map[string]string{"Depth": depth, "Content-Type": "application/xml"})
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	var multi struct {
		Responses []davResponse `xml:"response"`
	}
	if err := xml.NewDecoder(io.LimitReader(res.Body, 16<<20)).Decode(&multi); err != nil {
		return nil, errors.New("WebDAV 目录信息无法解析")
	}
	return multi.Responses, nil
}

func davEntry(name string, response davResponse) (Entry, bool) {
	for _, p := range response.PropStat {
		if !strings.Contains(p.Status, " 200 ") {
			continue
		}
		size, _ := strconv.ParseInt(p.Prop.Size, 10, 64)
		modified, _ := http.ParseTime(p.Prop.Modified)
		return Entry{Name: name, Directory: p.Prop.ResourceType.Collection != nil, Size: size, Modified: modified}, true
	}
	return Entry{}, false
}

func (d *davVolume) list(ctx context.Context, dir string) ([]Entry, error) {
	op, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	list, err := d.properties(op, dir, "1")
	if err != nil {
		return nil, err
	}
	parent := d.root.ResolveReference(&url.URL{Path: path.Join(d.root.Path, "/", dir)}).Path
	prefix := strings.TrimRight(parent, "/") + "/"
	out := make([]Entry, 0, len(list))
	for _, response := range list {
		u, err := url.Parse(response.Href)
		if err != nil || (u.Host != "" && !strings.EqualFold(u.Host, d.root.Host)) {
			continue
		}
		name, ok := strings.CutPrefix(strings.TrimRight(u.Path, "/"), prefix)
		if !ok || !validLeaf(name) {
			continue
		}
		if entry, ok := davEntry(name, response); ok {
			out = append(out, entry)
		}
	}
	return out, nil
}

func (d *davVolume) open(ctx context.Context, name string) (io.ReadCloser, Entry, error) {
	res, err := d.request(ctx, http.MethodGet, name, nil, 0, nil)
	if err != nil {
		return nil, Entry{}, err
	}
	modified, _ := http.ParseTime(res.Header.Get("Last-Modified"))
	return res.Body, Entry{Name: path.Base(name), Size: res.ContentLength, Modified: modified}, nil
}

func (d *davVolume) remove(ctx context.Context, name string) error {
	op, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if !tempName.MatchString(name) {
		list, err := d.properties(op, name, "0")
		if err != nil {
			return err
		}
		if len(list) != 1 {
			return os.ErrPermission
		}
		entry, ok := davEntry(name, list[0])
		if !ok || entry.Directory {
			return os.ErrPermission
		}
	}
	res, err := d.request(op, http.MethodDelete, name, nil, 0, nil)
	if err == nil {
		res.Body.Close()
	}
	return err
}

func (d *davVolume) create(context.Context, string) (fileWriter, error) { return nil, os.ErrInvalid }

func (d *davVolume) put(ctx context.Context, name string, file io.Reader, size int64) error {
	res, err := d.request(ctx, http.MethodPut, name, file, size, map[string]string{"If-None-Match": "*", "Content-Type": "application/octet-stream"})
	if err == nil {
		res.Body.Close()
	}
	return err
}

func (d *davVolume) exists(ctx context.Context, name string) (bool, error) {
	op, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	list, err := d.properties(op, name, "0")
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return len(list) > 0, nil
}

func (d *davVolume) publish(ctx context.Context, from, to string) error {
	op, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	res, err := d.request(op, "MOVE", from, nil, 0, map[string]string{"Destination": d.address(to), "Overwrite": "F"})
	if err == nil {
		res.Body.Close()
	}
	return err
}
