package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math"
	"os"
	"os/signal"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/clock"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/robot"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/robot/autoxing/cloud"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/robot/autoxing/local"
)

// Robot commands read their settings from the environment (.env):
//
//	ROBOT_ADDR      robot LAN address, e.g. 192.168.100.192 (port 8090 by default)
//	ROBOT_ID        robot serial number, as the cloud knows it
//	AX_APP_ID, AX_APP_SECRET, AX_APP_CODE   AutoXing cloud credentials
func runRobot(cmd string, args []string) error {
	fs := flag.NewFlagSet("robot "+cmd, flag.ContinueOnError)
	addr := fs.String("addr", os.Getenv("ROBOT_ADDR"), "robot LAN address")
	point := fs.String("point", "", "point name or id (goto)")
	yes := fs.Bool("yes", false, "really move the robot (goto)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *addr == "" {
		return errors.New("set ROBOT_ADDR in .env or pass -addr 192.168.x.x")
	}
	lc, err := local.New(*addr)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	switch cmd {
	case "probe":
		return probe(ctx, lc)
	case "points":
		return listPoints(ctx, lc)
	case "goto":
		return gotoPoint(ctx, lc, *point, *yes)
	case "stop":
		cctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := lc.CancelCurrentMove(cctx); err != nil {
			return err
		}
		fmt.Println("current move cancelled")
		return nil
	default:
		return errors.New(usage)
	}
}

// probe only reads: it never sends a command that moves the robot.
func probe(ctx context.Context, lc *local.Client) error {
	fmt.Printf("Robot on the LAN (%s)\n", lc.Base())
	failed := false
	check := func(name string, fn func(context.Context) (string, error)) {
		cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		detail, err := fn(cctx)
		if err != nil {
			failed = true
			fmt.Printf("  FAIL  %-12s %v\n", name, err)
			return
		}
		fmt.Printf("  ok    %-12s %s\n", name, detail)
	}

	check("device", func(ctx context.Context) (string, error) {
		d, err := lc.DeviceInfo(ctx)
		return fmt.Sprintf("%s, axbot %s", d.Device.Model, d.AxbotVersion), err
	})
	var mapID int
	check("map", func(ctx context.Context) (string, error) {
		m, err := lc.CurrentMap(ctx)
		mapID = m.ID
		return fmt.Sprintf("%d %q (overlays v%d)", m.ID, m.Name, m.OverlaysVersion), err
	})
	check("points", func(ctx context.Context) (string, error) {
		ps, err := lc.Points(ctx, mapID)
		count := map[robot.PointKind][]string{}
		for _, p := range ps {
			count[p.Kind] = append(count[p.Kind], p.Name)
		}
		return fmt.Sprintf("delivery %v, chargers %d", count[robot.PointDelivery], len(count[robot.PointCharger])), err
	})
	check("pose+battery", func(ctx context.Context) (string, error) {
		msgs, err := lc.Topics(ctx, []string{"/tracked_pose", "/battery_state"}, 5*time.Second)
		if err != nil {
			return "", err
		}
		var pose struct {
			Pos []float64 `json:"pos"`
			Ori float64   `json:"ori"`
		}
		var bat struct {
			Percentage float64 `json:"percentage"`
			Status     string  `json:"power_supply_status"`
		}
		parts := []string{}
		if json.Unmarshal(msgs["/tracked_pose"], &pose) == nil && len(pose.Pos) == 2 {
			parts = append(parts, fmt.Sprintf("x=%.2f y=%.2f yaw=%.0f°", pose.Pos[0], pose.Pos[1], pose.Ori*180/math.Pi))
		}
		if json.Unmarshal(msgs["/battery_state"], &bat) == nil && msgs["/battery_state"] != nil {
			parts = append(parts, fmt.Sprintf("battery %.0f%% %s", bat.Percentage*100, bat.Status))
		}
		if len(parts) == 0 {
			return "", errors.New("no pose or battery message within 5s")
		}
		return strings.Join(parts, ", "), nil
	})
	check("last move", func(ctx context.Context) (string, error) {
		ms, err := lc.Moves(ctx)
		if err != nil || len(ms) == 0 {
			return "none", err
		}
		m := ms[0]
		return fmt.Sprintf("#%d %s %s by %s at %s", m.ID, m.Type, m.State, m.Creator, time.Unix(m.CreateTime, 0).Format("2006-01-02 15:04")), nil
	})

	fmt.Println("AutoXing cloud")
	cfg := cloud.Config{AppID: os.Getenv("AX_APP_ID"), AppSecret: os.Getenv("AX_APP_SECRET"), AppCode: os.Getenv("AX_APP_CODE")}
	if !cfg.Complete() {
		fmt.Println("  skip  credentials  set AX_APP_ID, AX_APP_SECRET and AX_APP_CODE in .env to check the cloud")
		if failed {
			return errors.New("some robot checks failed")
		}
		return nil
	}
	cc, err := cloud.New(cfg, clock.System{})
	if err != nil {
		return err
	}
	robotID := os.Getenv("ROBOT_ID")
	check("token", func(ctx context.Context) (string, error) {
		_, err := cc.Token(ctx)
		return "issued by " + cc.Host(), err
	})
	check("business", func(ctx context.Context) (string, error) {
		bs, err := cc.Businesses(ctx)
		names := make([]string, 0, len(bs))
		for _, b := range bs {
			names = append(names, fmt.Sprintf("%s (%s)", b.Name, b.ID))
		}
		return strings.Join(names, ", "), err
	})
	check("robots", func(ctx context.Context) (string, error) {
		rs, err := cc.Robots(ctx)
		lines := make([]string, 0, len(rs))
		for _, r := range rs {
			mark := ""
			if r.RobotID == robotID {
				mark = " ← ROBOT_ID"
			}
			lines = append(lines, fmt.Sprintf("%s online=%v busy=%v battery=%.0f%s", r.RobotID, r.IsOnLine, r.IsTask, r.Battery, mark))
		}
		return strings.Join(lines, "; "), err
	})
	if robotID == "" {
		fmt.Println("  skip  areas        set ROBOT_ID (the robot's serial number) to list its maps and points")
	} else {
		check("areas+POIs", func(ctx context.Context) (string, error) {
			areas, err := cc.Areas(ctx, robotID)
			if err != nil {
				return "", err
			}
			parts := []string{}
			for _, a := range areas {
				pois, err := cc.POIs(ctx, a.ID)
				if err != nil {
					return "", err
				}
				parts = append(parts, fmt.Sprintf("%s %q: %d POIs", a.ID, a.Name, len(pois)))
			}
			return strings.Join(parts, "; "), nil
		})
	}
	if failed {
		return errors.New("some checks failed")
	}
	return nil
}

func listPoints(ctx context.Context, lc *local.Client) error {
	m, err := lc.CurrentMap(ctx)
	if err != nil {
		return err
	}
	ps, err := lc.Points(ctx, m.ID)
	if err != nil {
		return err
	}
	sort.SliceStable(ps, func(i, j int) bool { return ps[i].Kind < ps[j].Kind })
	fmt.Printf("map %d %q\n", m.ID, m.Name)
	fmt.Printf("%-9s %-36s %-26s %8s %8s %6s\n", "kind", "name", "id", "x", "y", "yaw°")
	for _, p := range ps {
		fmt.Printf("%-9s %-36s %-26s %8.2f %8.2f %6.0f\n", p.Kind, p.Name, p.ID, p.Pose.X, p.Pose.Y, p.Pose.Yaw*180/math.Pi)
	}
	return nil
}

// gotoPoint moves the robot to one delivery point and follows the move
// until it ends. Ctrl-C cancels the move.
func gotoPoint(ctx context.Context, lc *local.Client, name string, yes bool) error {
	if name == "" {
		return errors.New("-point is required, e.g. -point A (see rwctl robot points)")
	}
	m, err := lc.CurrentMap(ctx)
	if err != nil {
		return err
	}
	ps, err := lc.Points(ctx, m.ID)
	if err != nil {
		return err
	}
	var target *robot.Point
	for i, p := range ps {
		if p.ID == name || strings.EqualFold(p.Name, name) {
			target = &ps[i]
			break
		}
	}
	if target == nil {
		return fmt.Errorf("no point %q on map %d (see rwctl robot points)", name, m.ID)
	}
	fmt.Printf("target: %s %q at x=%.2f y=%.2f yaw=%.0f° on map %d\n",
		target.Kind, target.Name, target.Pose.X, target.Pose.Y, target.Pose.Yaw*180/math.Pi, m.ID)
	if !yes {
		fmt.Println("The robot will MOVE. Make sure the path is clear, then run again with -yes.")
		return nil
	}

	id, err := lc.MoveTo(ctx, target.Pose, 0.5)
	if err != nil {
		return err
	}
	fmt.Printf("move #%d started; Ctrl-C cancels it\n", id)
	last := ""
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			cctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := lc.CancelCurrentMove(cctx); err != nil {
				return fmt.Errorf("interrupted, and cancelling the move failed: %w", err)
			}
			fmt.Println("interrupted: move cancelled")
			return nil
		case <-tick.C:
			mv, err := lc.Move(ctx, id)
			if err != nil {
				fmt.Println("  status unavailable:", err)
				continue
			}
			if mv.State != last {
				last = mv.State
				fmt.Printf("  %s %s\n", time.Now().Format("15:04:05"), mv.State)
			}
			if mv.Terminal() {
				if mv.State == "failed" {
					return fmt.Errorf("move failed: %d %s", mv.FailReason, mv.FailReasonStr)
				}
				return nil
			}
		}
	}
}
