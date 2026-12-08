package syncstrm

func strmPathQueryValue(mode int, file *SyncFileCache) string {
	if file == nil {
		return ""
	}
	return StrmQueryPathValue(mode, file.GetFullRemotePath(), file.FileName)
}

func expectedStrmPathForSyncFile(mode int, file *SyncFileCache) string {
	return strmPathQueryValue(mode, file)
}
