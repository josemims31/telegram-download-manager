package main

import (
	"errors"
	"os"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"unicode"
)

var errNetworkMount = errors.New("网络保存目录未挂载")

type directoryProblem struct {
	Error    string   `json:"error"`
	Path     string   `json:"path"`
	Hint     string   `json:"hint,omitempty"`
	Commands []string `json:"commands,omitempty"`
	Detail   string   `json:"detail,omitempty"`
}

func testLocalDestination(dst *Destination) error {
	root, err := openLocalRoot(dst.Path)
	if err != nil {
		return err
	}
	defer root.Close()
	mounted := networkVolume(root)
	if dst.RequireNetworkMount && !mounted {
		return errNetworkMount
	}
	dst.RequireNetworkMount = mounted
	name := ".tdm-" + newID() + ".part"
	file, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, writeErr := file.Write([]byte{0})
	closeErr := file.Close()
	removeErr := root.Remove(name)
	return errors.Join(writeErr, closeErr, removeErr)
}

func localWriteProblem(path string, network bool, err error) directoryProblem {
	result := directoryProblem{Error: "无法在本地保存目录写入", Path: path}
	if errors.Is(err, errNetworkMount) {
		result.Error = errNetworkMount.Error()
		return result
	}
	// Paths that contain control characters are never embedded in commands.
	canShowCommands := runtime.GOOS == "linux" && !strings.ContainsFunc(path, unicode.IsControl)
	switch {
	case errors.Is(err, syscall.EROFS):
		result.Error = "这个目录对本软件是只读的"
		result.Hint = "请确认磁盘或网络挂载可写。"
		if canShowCommands {
			result.Hint = "如果磁盘或网络挂载本身可写，请编辑 /etc/systemd/system/tdm.service.d/override.conf 文件\n在 [Service] 下添加下面的 ReadWritePaths 一行。文件不存在时，请创建目录和文件，并写入下面两行。保存后执行下方命令重启软件。"
			unitPath := strconv.Quote("-" + strings.ReplaceAll(path, "%", "%%"))
			result.Commands = []string{
				"[Service]\nReadWritePaths=" + unitPath,
				"sudo systemctl daemon-reload && sudo systemctl restart tdm",
			}
		}
	case errors.Is(err, os.ErrPermission):
		result.Error = "下载服务没有该目录的写入或访问权限"
		result.Hint = "请给下载服务账号授予该目录的读写和进入权限，父目录也需要允许该账号进入。"
		if network {
			result.Hint = "请在共享服务器上给下载服务的数字 UID 或映射账号授予读写权限。"
			result.Detail = "UID " + strconv.Itoa(os.Geteuid())
		} else if canShowCommands {
			safePath := "'" + strings.ReplaceAll(path, "'", "'\"'\"'") + "'"
			result.Commands = []string{"sudo setfacl -m u:" + strconv.Itoa(os.Geteuid()) + ":rwx -- " + safePath}
		}
	default:
		var pathError *os.PathError
		if errors.As(err, &pathError) {
			err = pathError.Err
		}
		result.Detail = err.Error()
	}
	return result
}
