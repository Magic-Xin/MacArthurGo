package plugins

import (
	"MacArthurGo/base"
	"MacArthurGo/internal/jmcomic"
	"MacArthurGo/plugins/essentials"
	"MacArthurGo/structs"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path"
	"path/filepath"
	"sync"
	"time"

	jmapi "github.com/laoin114514/jmapi"
)

type JM struct {
	service  *jmcomic.Service
	password string
	jobs     chan struct{}

	jobMu    sync.Mutex
	stopping bool
	wg       sync.WaitGroup

	contextMu sync.RWMutex
	ctx       context.Context
	cancel    context.CancelFunc

	upload    FileUploader
	serverDir string
	dataDir   string
}

// FileUploader consumes the file before returning. The caller owns cleanup.
type FileUploader interface {
	Upload(context.Context, *structs.MessageStruct, string, string) error
}

func registerJM(upload FileUploader) error {
	config := base.Config.Plugins.JM
	if config.Enable && upload == nil {
		return errors.New("JM requires a file uploader")
	}
	if config.DataDir == "" {
		config.DataDir = "data/jm"
	}
	service, err := jmcomic.NewService(jmcomic.Options{
		DataDir:        config.DataDir,
		Timeout:        time.Duration(config.TimeoutSeconds) * time.Second,
		RetryTimes:     config.RetryTimes,
		ImageWorkers:   config.ImageWorkers,
		ChapterWorkers: config.ChapterWorkers,
	})
	if err != nil {
		return err
	}
	maxJobs := config.MaxConcurrentJobs
	if maxJobs <= 0 {
		maxJobs = 2
	}
	ctx, cancel := context.WithCancel(context.Background())
	handler := &JM{
		service:   service,
		password:  config.PDFPassword,
		jobs:      make(chan struct{}, maxJobs),
		ctx:       ctx,
		cancel:    cancel,
		upload:    upload,
		dataDir:   config.DataDir,
		serverDir: config.ServerDataDir,
	}
	return essentials.Register(&essentials.Plugin{
		Name:    "JM 本子下载",
		Enabled: config.Enable,
		Args:    []string{"/jm", "/jmc", "/jmi"},
		Handler: handler,
	})
}

func (j *JM) Start(ctx context.Context, _ chan<- []byte) {
	j.contextMu.Lock()
	if j.cancel != nil {
		j.cancel()
	}
	j.ctx, j.cancel = context.WithCancel(ctx)
	j.contextMu.Unlock()
}

func (j *JM) Stop() error {
	j.jobMu.Lock()
	j.stopping = true
	j.contextMu.RLock()
	cancel := j.cancel
	j.contextMu.RUnlock()
	if cancel != nil {
		cancel()
	}
	j.jobMu.Unlock()

	j.wg.Wait()

	return nil
}

func (j *JM) ReceiveMessage(message *structs.MessageStruct, send chan<- []byte) {
	if message == nil || !isJMCommand(message.Command) {
		return
	}
	ctx := j.currentContext()
	segments := message.CleanMessage
	if segments == nil {
		segments = message.Message
	}
	request, err := jmcomic.ParseRequest(message.Command, segments)
	if err != nil {
		j.send(ctx, send, essentials.SendMsg(message, err.Error(), nil, false, true, ""))
		return
	}
	if err := jmcomic.ValidateDownloadRequest(request); err != nil {
		j.send(ctx, send, essentials.SendMsg(message, err.Error(), nil, false, true, ""))
		return
	}
	if !j.startJob() {
		j.send(ctx, send, essentials.SendMsg(message, "JM 任务已满，请稍后再试", nil, false, true, ""))
		return
	}

	if status := jmcomic.ProgressMessage(request); status != "" {
		j.send(ctx, send, essentials.SendMsg(message, status, nil, false, true, ""))
	}
	origin := *message
	go j.runJob(request, origin, send)
}

func (*JM) ReceiveEcho(*structs.EchoMessageStruct, chan<- []byte) {}

func (j *JM) runJob(request jmcomic.Request, origin structs.MessageStruct, send chan<- []byte) {
	defer j.finishJob()
	defer func() {
		if recovered := recover(); recovered != nil {
			log.Printf("JM job panic: %v", recovered)
			j.send(j.currentContext(), send, essentials.SendMsg(&origin, "JM 处理失败，请稍后重试", nil, false, true, ""))
		}
	}()

	ctx := j.currentContext()
	if request.Kind == jmcomic.RequestInfo {
		album, err := j.service.GetAlbum(ctx, request.AlbumID)
		if err != nil {
			j.reportJobError(ctx, send, &origin, request, err)
			return
		}
		j.send(ctx, send, essentials.SendMsg(&origin, jmcomic.FormatAlbumInfo(album), nil, false, true, ""))
		return
	}

	var (
		result *jmcomic.DownloadResult
		err    error
	)
	if request.Kind == jmcomic.RequestAlbum {
		result, err = j.service.DownloadAlbumWithMetadata(ctx, request.AlbumID, j.password, func(album *jmapi.AlbumDetail) {
			j.send(ctx, send, essentials.SendMsg(&origin, jmcomic.FormatDownloadProgress(album), nil, false, true, ""))
		})
	} else {
		result, err = j.service.DownloadChapter(ctx, request.AlbumID, request.Sequence, j.password)
	}
	if err != nil {
		j.reportJobError(ctx, send, &origin, request, err)
		return
	}
	defer func() {
		if err := os.RemoveAll(result.WorkDir); err != nil {
			log.Printf("JM cleanup: %v", err)
		}
	}()
	if ctx.Err() != nil {
		return
	}
	remote, err := uploadPath(j.dataDir, j.serverDir, result.Path)
	if err != nil {
		j.reportJobError(ctx, send, &origin, request, err)
		return
	}
	status := fmt.Sprintf("PDF 已生成，共 %d 页，正在上传。\n打开密码：%s", result.PageCount, j.password)
	j.send(ctx, send, essentials.SendMsg(&origin, status, nil, false, true, ""))
	if err := j.upload.Upload(ctx, &origin, remote, result.UploadName); err != nil && ctx.Err() == nil {
		log.Printf("JM upload: %v", err)
		j.send(ctx, send, essentials.SendMsg(&origin, "PDF 上传未确认，请检查文件是否送达", nil, false, true, ""))
	}
}

func uploadPath(local, remote, file string) (string, error) {
	root, err := filepath.Abs(local)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(root, file)
	if err != nil || !filepath.IsLocal(rel) {
		return "", errors.New("file outside JM directory")
	}
	if remote == "" {
		remote = filepath.ToSlash(root)
	}
	remote, err = base.ServerDirectory(remote)
	if err != nil {
		return "", err
	}
	return path.Join(remote, filepath.ToSlash(rel)), nil
}

func (j *JM) reportJobError(ctx context.Context, send chan<- []byte, origin *structs.MessageStruct, request jmcomic.Request, err error) {
	if errorsIsContext(err) || ctx.Err() != nil {
		return
	}
	log.Printf("JM command %d for album %s failed: %v", request.Kind, request.AlbumID, err)
	errorText := []rune(err.Error())
	if len(errorText) > 200 {
		errorText = append(errorText[:200], '…')
	}
	j.send(ctx, send, essentials.SendMsg(origin, "JM 处理失败："+string(errorText), nil, false, true, ""))
}

func (j *JM) startJob() bool {
	j.jobMu.Lock()
	defer j.jobMu.Unlock()
	if j.stopping {
		return false
	}
	select {
	case j.jobs <- struct{}{}:
		j.wg.Add(1)
		return true
	default:
		return false
	}
}

func (j *JM) finishJob() {
	<-j.jobs
	j.wg.Done()
}

func (j *JM) currentContext() context.Context {
	j.contextMu.RLock()
	defer j.contextMu.RUnlock()
	if j.ctx == nil {
		return context.Background()
	}
	return j.ctx
}

func (j *JM) send(ctx context.Context, send chan<- []byte, payload []byte) {
	if len(payload) == 0 {
		return
	}
	select {
	case send <- payload:
	case <-ctx.Done():
	}
}

func isJMCommand(command string) bool {
	return command == "/jm" || command == "/jmc" || command == "/jmi"
}

func errorsIsContext(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}
