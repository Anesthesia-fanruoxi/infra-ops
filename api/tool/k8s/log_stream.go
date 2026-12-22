package k8s

import (
	"bufio"
	"encoding/json"
	"fmt"
	"github.com/gin-gonic/gin"
	"io"
	"strings"
)

func (h handler) logStream(c *gin.Context) {
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-store")
	send := func(event string, data any) {
		b, _ := json.Marshal(data)
		fmt.Fprintf(c.Writer, "event: %s\ndata: %s\n\n", event, b)
		c.Writer.Flush()
	}
	ns, name, container := c.Query("ns"), c.Query("name"), c.Query("container")
	tail := c.Query("tail")
	switch tail {
	case "100", "500", "1000":
	default:
		tail = "300"
	}
	if c.Param("kind") != "logs" || !valid.MatchString(ns) || !valid.MatchString(name) || !valid.MatchString(container) {
		send("fault", "日志参数无效")
		return
	}
	v, err := h.load(c, c.Param("id"))
	if err != nil {
		send("fault", err.Error())
		return
	}
	path := "/api/v1/namespaces/" + ns + "/pods/" + name + "/log?follow=true&tailLines=" + tail + "&container=" + container
	if c.Query("previous") == "true" {
		path = strings.Replace(path, "follow=true", "follow=false&previous=true", 1)
	}
	stream, err := v.open(c.Request.Context(), path, "")
	if err != nil {
		send("fault", err.Error())
		return
	}
	defer stream.Close()
	send("connected", true)
	reader := bufio.NewReaderSize(stream, 64<<10)
	var batch []string
	for c.Request.Context().Err() == nil {
		line, e := reader.ReadSlice('\n')
		if len(line) > 0 {
			batch = append(batch, string(line))
		}
		if len(batch) > 0 && (len(batch) >= 100 || reader.Buffered() == 0 || e != nil) {
			send("lines", batch)
			batch = batch[:0]
		}
		if e != nil && e != bufio.ErrBufferFull {
			if e == io.EOF {
				send("ended", true)
			} else {
				send("fault", "日志流中断")
			}
			return
		}
	}
}
