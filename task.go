package main

import (
	"fmt"
	"log"
	"os/exec"
	"path/filepath"
	"webhook-go/utils"
)

var running = false
var queue []*TaskQueue

type TaskQueue struct {
	Id string
	// Config 为入队时刻的配置快照，避免任务执行期间被热加载改动
	Config Config
}

// AddNewTask add new task
func AddNewTask(id string, cfg Config) {
	queue = append(queue, &TaskQueue{Id: id, Config: cfg})
	checkoutTaskStatus()
}

func checkoutTaskStatus() {
	if running {
		return
	}
	if len(queue) > 0 {
		go startTask(queue[0])
	}
}

func startTask(task *TaskQueue) {
	commands := task.Config.Commands
	running = true
	for _, v := range commands {
		filePath, err := filepath.Abs(v)
		if err != nil {
			utils.Log2file(fmt.Sprintf("部署失败：%s", err), task.Config.LogName(task.Id))
			return
		}
		out, err := exec.Command("sh", filePath).Output()
		log.Println(filePath, "执行结果：", string(out))
		utils.Log2file(fmt.Sprintf("%s执行结果：%s", filePath, string(out)), task.Config.LogName(task.Id))
		if err == nil {
			utils.Log2file(fmt.Sprintf("部署成功：%s", filePath), task.Config.LogName(task.Id))
		} else {
			log.Fatal(filePath, "执行错误：", err)
			utils.Log2file(fmt.Sprintf("部署失败：%s %s", filePath, err), task.Config.LogName(task.Id))
			// 如果执行失败则添加到队列末尾，等待稍后继续执行
			//queue = append(queue, task)
		}
	}
	queue = queue[:0]
	running = false
	checkoutTaskStatus()
}
