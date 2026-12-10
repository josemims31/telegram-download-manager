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
	Path     string   `json:"path,omitempty"`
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
		result.Error = path + "对本软件是只读的"
		result.Path = ""
		result.Hint = "请确认磁盘或网络挂载可写。"
		if canShowCommands {
			result.Error += "，请在ssh执行以下命令授权"
			result.Hint = ""
			setting := "ReadWritePaths=" + strconv.Quote("-"+strings.ReplaceAll(path, "%", "%%"))
			result.Commands = []string{tdmOverrideCommand(shellQuote(setting))}
		}
	case errors.Is(err, os.ErrPermission):
		result.Error = "下载服务没有该目录的写入或访问权限"
		result.Hint = "请给下载服务账号授予该目录的读写和进入权限，父目录也需要允许该账号进入。"
		if nfs, gid := nfsWriteGroup(path); nfs {
			return nfsWriteProblem(result, gid)
		} else if network {
			result.Hint = "请在共享服务器上给下载服务的数字 UID 或映射账号授予读写权限。"
			result.Detail = "UID " + strconv.Itoa(os.Geteuid())
		} else if canShowCommands {
			result.Commands = []string{"sudo setfacl -m u:" + strconv.Itoa(os.Geteuid()) + ":rwx -- " + shellQuote(path)}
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

func nfsWriteProblem(result directoryProblem, gid string) directoryProblem {
	result.Error = "下载服务无法写入这个 NFS 目录"
	result.Detail = "UID " + strconv.Itoa(os.Geteuid())
	result.Hint = "请确认 NFS 共享允许此服务账号或其所属组写入。没有可写身份时，请联系共享管理员。"
	if gid != "" {
		result.Detail += " / GID " + gid
		result.Hint = "目录的所属组已有写权限。若共享按 UID/GID 授权且管理员允许使用此组，请在本机以 root 执行命令并输入显示的 GID。"
		result.Commands = []string{"printf 'Authorized NFS group ID: ' && read -r tdm_gid && " +
			`test "$tdm_gid" = ` + gid + " && " + tdmOverrideCommand(`"SupplementaryGroups=$tdm_gid"`)}
	}
	return result
}

func tdmOverrideCommand(quotedSetting string) string {
	const overrideDir = "/etc/systemd/system/tdm.service.d"
	return "mkdir -p " + overrideDir +
		" && { echo && echo '[Service]' && printf '%s\\n' " + quotedSetting +
		"; } >> " + overrideDir + "/override.conf && systemctl daemon-reload && systemctl restart tdm"
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}
