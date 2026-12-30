#!/bin/bash

# 交叉编译全部受支持平台，产物输出到 build/，供发布流程上传为 release 附件。
# 保留原有平台过滤规则：跳过 android、ios 与 darwin arm 架构；统一关闭 CGO，去除调试信息与符号表。
set -euo pipefail

# 脚本当前目录绝对路径
project_path=$(
  cd "$(dirname "$0")" || exit
  pwd
)
# 脚本当前目录名，作为二进制文件名前缀
project_name="${project_path##*/}"

# 切到脚本所在目录，保证 build/ 产物落在仓库内，不受调用方当前目录影响
cd "$project_path"

mkdir -p build

# 先获取全部 os/arch 组合，命令失败时在 set -e 下直接终止脚本
dist_list=$(go tool dist list)
for item in ${dist_list}; do
  os=${item%/*}
  arch=${item#*/}

  # 忽略以下平台的编译
  if [[ "$os" == "android" ]] || [[ "$os" == "ios" ]] || [[ "$os" == "darwin" && "$arch" == *arm* ]]; then
    continue
  fi

  # 指定编译的二进制文件名，Windows 追加 .exe 后缀
  binary_file="build/${project_name}_${os}_${arch}"
  if [ "$os" == "windows" ]; then
    binary_file="$binary_file".exe
  fi

  echo "编译 ${os}/${arch} -> ${binary_file}"
  CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build -trimpath -ldflags="-s -w" -o "$binary_file"
done
