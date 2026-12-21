// Package fsinfo 提供跨平台的文件属主与磁盘用量查询。
//
// Linux/macOS 走 stat(2)/statfs(2)；Windows 没有 uid 概念（返回 ok=false），
// 磁盘用量走 GetDiskFreeSpaceEx。调用方只把 ok=false 当成「这项测不到」，
// 不要据此拒绝请求。
package fsinfo

import "os"

// UID 返回文件属主 uid。Windows 或取不到时 ok=false。
func UID(fi os.FileInfo) (uid int, ok bool) { return fileUID(fi) }

// Inode 返回文件 inode。Windows 或取不到时返回 0。
func Inode(fi os.FileInfo) uint64 { return fileInode(fi) }

// DiskUsage 返回 path 所在分区的总容量与已用量（字节）。
func DiskUsage(path string) (total, used int64, ok bool) { return diskUsage(path) }
