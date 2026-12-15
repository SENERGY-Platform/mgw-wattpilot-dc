/*
 * Copyright (c) 2026 InfAI (CC SES)
 *
 * Licensed under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 *    http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

package main

import (
	"context"
	"fmt"
	"os"
	"sync"
	"syscall"
	"time"

	"github.com/SENERGY-Platform/mgw-dc-lib-go/pkg/configuration"
	"github.com/SENERGY-Platform/mgw-dc-lib-go/pkg/mgw"
	"github.com/SENERGY-Platform/mgw-wattpilot-dc/pkg/config"
	"github.com/SENERGY-Platform/mgw-wattpilot-dc/pkg/connector"
	"github.com/SENERGY-Platform/mgw-wattpilot-dc/pkg/devicetype"
	"github.com/SENERGY-Platform/mgw-wattpilot-dc/pkg/platform"
	"github.com/SENERGY-Platform/mgw-wattpilot-dc/pkg/state"
	"github.com/SENERGY-Platform/mgw-wattpilot-dc/pkg/util"
	"github.com/SENERGY-Platform/mgw-wattpilot-dc/pkg/wattpilot"
)

func main() {
	ec := 0
	defer func() {
		os.Exit(ec)
	}()

	config.ParseFlags()
	cfg, err := config.New(config.ConfPath)
	if err != nil {
		// the messages of config.New never contain the export keys
		_, _ = fmt.Fprintln(os.Stderr, err)
		ec = 1
		return
	}
	util.InitStructLogger(cfg.LogLevel)
	logger := util.Logger

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		util.Wait(ctx, logger, syscall.SIGINT, syscall.SIGTERM, syscall.SIGQUIT)
		cancel()
	}()

	imp, err := cfg.Import()
	if err != nil {
		logger.Error("invalid configuration", "error", err)
		ec = 1
		return
	}
	st, err := state.Load(cfg.StateFile)
	if err != nil {
		logger.Error("unable to read state", "error", err)
		ec = 1
		return
	}
	platformClient := platform.New(cfg.PlatformApiUrl)
	conn := connector.New(
		wattpilot.New(cfg.WattpilotApiUrl).WithLogger(logger),
		platformClient,
		platformClient,
		devicetype.Protocol{Id: cfg.PlatformProtocolId, SegmentId: cfg.PlatformProtocolSegmentId},
		cfg.Keys(),
		connector.Options{
			IdPrefix:       cfg.DeviceIdPrefix,
			Interval:       cfg.PollInterval.Value(),
			Lookback:       cfg.Lookback.Value(),
			ImportValue:    imp.Value,
			ImportStart:    imp.Start,
			ImportChunk:    cfg.ImportChunk.Value(),
			ImportMaxEmpty: cfg.ImportEmptyChunks,
			ImportPause:    time.Second,
		},
		st,
		logger,
	)

	wg := &sync.WaitGroup{}
	mgwClient, err := mgw.New[connector.Device](configuration.Config{
		ConnectorId:   cfg.ConnectorId,
		MgwMqttBroker: cfg.MgwMqttBroker,
		MgwMqttUser:   cfg.MgwMqttUser,
		MgwMqttPw:     cfg.MgwMqttPw.Value(),
		Debug:         cfg.LogLevel == "debug",
	}, ctx, wg, conn.Refresh)
	if err != nil {
		logger.Error("unable to connect to mgw broker", "error", err)
		ec = 1
		return
	}
	conn.SetMgw(mgwClient)

	logger.Info("started", "wallboxes", len(cfg.Keys()), "poll_interval", cfg.PollInterval.Value().String(), "lookback", cfg.Lookback.Value().String(), "import", imp.Value)
	conn.Run(ctx)
	wg.Wait()
}
