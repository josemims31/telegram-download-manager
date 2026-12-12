package main

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"unicode"
)

var errNetworkMount = errors.New("网络下载目录未挂载")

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

type accessInfo struct {
	known, nfs, network, readOnly, sandbox, owner bool
}

// A later mount can be writable in the current namespace but read-only
// once systemd rebuilds it. nil means there is no strict service sandbox.
func restartProblem(path string, paths []string, err error) *directoryProblem {
	if err != nil {
		return &directoryProblem{Error: "当前可写，但无法核实服务重启后的写入权限", Path: path,
			Hint: "请检查 busctl 是否可用，以及服务能否读取 systemd 配置。"}
	}
	if paths == nil {
		return nil
	}
	for _, base := range paths {
		base = strings.TrimLeft(base, "-+")
		if filepath.IsAbs(base) && within(base, path) {
			return nil
		}
	}
	p := &directoryProblem{Error: "当前可写，但服务重启后目录可能变为只读", Path: path}
	if safeGrantPath(path) {
		p.Hint = "请在 SSH 中以 root 执行以下命令。服务重启后请重新登录并检测目录。"
		p.Commands = []string{writableHostPath(path) + tdmOverrideCommand(path)}
	}
	return p
}

func safeGrantPath(path string) bool {
	return filepath.IsAbs(path) && filepath.Clean(path) == path && path != "/" &&
		!strings.ContainsFunc(path, unicode.IsControl)
}

func writableMount(path, mounts string, host bool) bool {
	best := 0
	writable := false
	for line := range strings.SplitSeq(mounts, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 10 {
			continue
		}
		mount := strings.ReplaceAll(fields[4], `\040`, " ")
		mount = strings.ReplaceAll(mount, `\134`, "\\")
		if len(mount) < best || mount != "/" && path != mount && !strings.HasPrefix(path, mount+"/") {
			continue
		}
		best = len(mount)
		isRW := func(options string) bool {
			return strings.HasPrefix(options, "rw,") || options == "rw"
		}
		writable = isRW(fields[len(fields)-1]) && (!host || isRW(fields[5]))
	}
	return writable
}

func localWriteProblem(path string, network bool, err error) directoryProblem {
	if errors.Is(err, errNetworkMount) {
		return directoryProblem{Error: errNetworkMount.Error(), Path: path}
	}
	if errors.Is(err, syscall.EROFS) || errors.Is(err, os.ErrPermission) {
		return permissionAdvice(path, network, err, directoryAccess(path))
	}
	var pathError *os.PathError
	if errors.As(err, &pathError) {
		err = pathError.Err
	}
	return directoryProblem{Error: "无法在本地下载目录写入", Path: path, Detail: err.Error()}
}

func permissionAdvice(path string, network bool, err error, info accessInfo) directoryProblem {
	result := directoryProblem{Error: "下载服务没有该目录的写入或访问权限", Path: path}
	safe := info.known && safeGrantPath(path)
	uid := strconv.Itoa(os.Geteuid())
	if info.readOnly || errors.Is(err, syscall.EROFS) {
		result.Error = "目录只读"
		result.Hint = "请确认磁盘或网络挂载可写。"
		if safe && info.sandbox {
			result.Error = "目录对下载服务只读"
			result.Hint = "请在 SSH 中以 root 执行以下命令。服务重启后请重新登录并保存。"
			command := tdmOverrideCommand(path)
			if !info.network && !network && os.Geteuid() != 0 {
				// A read-only service mount can mask a second, local permission
				// error. Recheck as the service user in the host namespace.
				check := "runuser -u telegram-download-manager -- test "
				command = "test \"$(id -u telegram-download-manager)\" = " + uid + " && { " + check + "-r " + shellQuote(path) + " && " + check + "-w " + shellQuote(path) + " && " + check + "-x " +
					shellQuote(path) + " || " + localGrant(path, uid, info.owner) + "; } && " + command
			}
			result.Commands = []string{writableHostPath(path) + command}
		}
		return result
	}
	if info.nfs || info.network || network {
		if info.nfs {
			result.Error = "下载服务无法写入这个 NFS 目录"
		}
		result.Hint = "请在共享服务器上给下载服务的数字 UID 或映射账号授予读写权限。"
		result.Detail = "UID " + uid
		return result
	}
	result.Hint = "请给下载服务账号授予该目录的读写和进入权限，父目录也需要允许该账号进入。"
	if safe && os.Geteuid() != 0 && errors.Is(err, syscall.EACCES) {
		result.Hint = "请在 SSH 中以 root 执行以下命令，然后重新检测并保存。"
		result.Commands = []string{writableHostPath(path) + localGrant(path, uid, info.owner)}
	}
	return result
}

func writableHostPath(path string) string {
	quoted := shellQuote(path)
	return "test \"$(realpath -e -- " + quoted + ")\" = " + quoted +
		" && findmnt -n -o VFS-OPTIONS -T " + quoted + " | grep -Eq '(^|,)rw(,|$)' && "
}

func localGrant(path, uid string, owner bool) string {
	if owner {
		return "chmod u+rwx -- " + shellQuote(path)
	}
	return "(command -v setfacl >/dev/null || apt-get install -y acl) && setfacl -m u:" + uid + ":rwx -- " + shellQuote(path)
}

func tdmOverrideCommand(path string) string {
	const dir = "/etc/systemd/system/tdm.service.d"
	file := fmt.Sprintf("%s/download-%x.conf", dir, sha256.Sum256([]byte(path)))
	setting := "ReadWritePaths=" + strconv.Quote("-"+strings.ReplaceAll(path, "%", "%%"))
	return "mkdir -p " + dir +
		" && printf '%s\\n' '[Service]' " + shellQuote(setting) + " > " + file +
		" && systemctl daemon-reload && systemctl restart tdm"
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}
