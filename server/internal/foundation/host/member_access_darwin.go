//go:build darwin

package host

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strconv"
)

// MemberAccess 只授予該成員 uid 存取 coordinator 建立的物件；不開放群組權限。
func MemberAccess(ctx context.Context, path string, uid uint32, writable bool) error {
	if uid == 0 {
		return invalidRequest("errors.invalid_worker_identity")
	}
	file, err := openNoFollow(path, false)
	if err != nil {
		return err
	}
	defer file.Close()
	if !writable {
		// clonefile 會保留來源 ACL；只改 mode 無法移除繼承的寫權。
		cmd := exec.CommandContext(ctx, "/bin/chmod", "-N", "/dev/fd/3")
		cmd.ExtraFiles = []*os.File{file}
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("清除版本 fd 的繼承 ACL: %w", err)
		}
	}
	if uid == uint32(os.Geteuid()) {
		return nil
	}
	info, err := file.Stat()
	if err != nil {
		return err
	}
	perms := "read,readattr,readextattr,readsecurity"
	if info.IsDir() {
		perms = "list,search,readattr,readextattr,readsecurity"
	}
	if writable {
		perms = "read,write,execute,delete,append,readattr,writeattr,readextattr,writeextattr,list,search,add_file,add_subdirectory,delete_child,file_inherit,directory_inherit"
	}
	return applyDarwinACEFile(ctx, file, "user:"+strconv.FormatUint(uint64(uid), 10)+" allow "+perms)
}
