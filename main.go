package main

import (
	"flag"
	"log"
	"time"
)

// 获取地址，如果没传默认值为0.0.0.0
func Host() (host string) {
	flag.StringVar(&host, "h", "0.0.0.0", "默认地址:0.0.0.0")
	flag.Parse()
	return host
}

// 获取传入参数的端口，如果没传默认值为8000
func Port() (port string) {
	flag.StringVar(&port, "p", "8000", "默认端口:8000")
	flag.Parse()
	return port

	//if len(os.Args[1:]) == 0 {
	//	return ":8000"
	//}
	//return ":" + os.Args[1]
}

func main() {
	store, err := newConfigStore(configPath)
	if err != nil {
		log.Fatal("加载配置失败: ", err)
	}

	listenErr := StartService(Host(), Port(), store, 10*time.Minute, 2)
	if listenErr != nil {
		log.Fatal("ListenAndServer error: ", listenErr)
	}

}
