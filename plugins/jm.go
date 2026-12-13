package plugins

import (
	"MacArthurGo/base"
	"MacArthurGo/internal/bot"
	"MacArthurGo/internal/jmcomic"
	"MacArthurGo/plugins/essentials"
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

	serverDir string
	dataDir   string
}

func registerJM() error {
	config := base.Config.Plugins.JM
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
		dataDir:   config.DataDir,
		serverDir: config.ServerDataDir,
	}
	return essentials.Register(&essentials.Plugin{CommandsOnly: true,
		Name:    "JM 本子下载",
		Enabled: config.Enable,
		Args:    []string{"/jm", "/jmc", "/jmi"},
		Handler: handler,
	})
}

func (j *JM) Start(send bot.Session) {
	j.contextMu.Lock()
	if j.cancel != nil {
		j.cancel()
	}
	j.ctx, j.cancel = context.WithCancel(send.Ctx)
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

func (j *JM) ReceiveMessage(message *bot.Message, send bot.Session) {
	if message == nil || !isJMCommand(message.Command) {
		return
	}
	send.Ctx = j.currentContext()
	segments := message.Args
	if segments == nil {
		segments = message.Segments
	}
	request, err := jmcomic.ParseRequest(message.Command, segments)
	if err != nil {
		send.Reply(message, bot.Text(err.Error()))
		return
	}
	if err := jmcomic.ValidateDownloadRequest(request); err != nil {
		send.Reply(message, bot.Text(err.Error()))
		return
	}
	if !j.startJob() {
		send.Reply(message, bot.Text("JM 任务已满，请稍后再试"))
		return
	}

	if status := jmcomic.ProgressMessage(request); status != "" {
		send.Reply(message, bot.Text(status))
	}
	origin := *message
	go j.runJob(request, origin, send)
}

func (j *JM) runJob(request jmcomic.Request, origin bot.Message, send bot.Session) {
	defer j.finishJob()
	defer func() {
		if recovered := recover(); recovered != nil {
			log.Printf("JM job panic: %v", recovered)
			send.Reply(&origin, bot.Text("JM 处理失败，请稍后重试"))
		}
	}()

	ctx := j.currentContext()
	if request.Kind == jmcomic.RequestInfo {
		album, err := j.service.GetAlbum(ctx, request.AlbumID)
		if err != nil {
			j.reportJobError(ctx, send, &origin, request, err)
			return
		}
		send.Reply(&origin, bot.Text(jmcomic.FormatAlbumInfo(album)))
		return
	}

	var (
		result *jmcomic.DownloadResult
		err    error
	)
	if request.Kind == jmcomic.RequestAlbum {
		result, err = j.service.DownloadAlbumWithMetadata(ctx, request.AlbumID, j.password, func(album *jmapi.AlbumDetail) {
			send.Reply(&origin, bot.Text(jmcomic.FormatDownloadProgress(album)))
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
	send.Reply(&origin, bot.Text(status))
	if err := send.API.UploadFile(ctx, origin.Target(), remote, result.UploadName); err != nil && ctx.Err() == nil {
		log.Printf("JM upload: %v", err)
		send.Reply(&origin, bot.Text("PDF 上传未确认，请检查文件是否送达"))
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

func (j *JM) reportJobError(ctx context.Context, send bot.Session, origin *bot.Message, request jmcomic.Request, err error) {
	if errorsIsContext(err) || ctx.Err() != nil {
		return
	}
	log.Printf("JM command %d for album %s failed: %v", request.Kind, request.AlbumID, err)
	errorText := []rune(err.Error())
	if len(errorText) > 200 {
		errorText = append(errorText[:200], '…')
	}
	send.Reply(origin, bot.Text("JM 处理失败："+string(errorText)))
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

func isJMCommand(command string) bool {
	return command == "/jm" || command == "/jmc" || command == "/jmi"
}

func errorsIsContext(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}
