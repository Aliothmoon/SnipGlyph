//go:build windows

package app

import (
	"context"
	"fmt"
	"image"
	"math"
	"time"

	"SnipGlyph/internal/cloud"
	"SnipGlyph/internal/config"
	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/toast"
	"SnipGlyph/internal/winclip"
)

func toCloudProfile(cp config.CloudProfile) cloud.Profile {
	return cloud.Profile{
		ID:           cp.ID,
		Name:         cp.Name,
		Endpoint:     cp.Endpoint,
		Region:       cp.Region,
		Bucket:       cp.Bucket,
		AccessKey:    cp.AccessKey,
		SecretKey:    string(cp.SecretKey),
		SessionToken: string(cp.SessionToken),
		KeyPrefix:    cp.KeyPrefix,
		CDNBaseURL:   cp.CDNBaseURL,
		PathStyle:    cp.PathStyle,
		CopyFormat:   cp.CopyFormat,
	}
}

func testCloudProfile(ctx context.Context, cp config.CloudProfile, proxy string) error {
	return cloud.TestProfile(ctx, toCloudProfile(cp), proxy)
}

func (a *App) uploadImageToCloud(img *image.NRGBA) {
	if img == nil || img.Bounds().Empty() {
		return
	}
	cfgSnap := a.configSnapshot()
	cp, ok := cfgSnap.Suite.Cloud.ActiveProfile()
	if !ok {
		toast.Show(i18n.Tr("请先在「设置 › AI 与集成」中配置 S3 云图床"), image.Rectangle{})
		return
	}
	proxy := cfgSnap.Suite.Cloud.Proxy
	if proxy == "" {
		proxy = cfgSnap.Translate.Baidu.Proxy
	}
	toast.Show(i18n.Tr("正在编码并上传到云图床…"), image.Rectangle{})
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	var lastPct int
	name := fmt.Sprintf("snipglyph_%s.png", time.Now().Format("20060102_150405"))
	pubURL, err := cloud.UploadImage(ctx, toCloudProfile(cp), img, name, proxy, func(stage string, pct float64) {
		p := int(math.Round(pct * 100))
		if stage == "upload" && p-lastPct >= 25 && p < 100 {
			lastPct = p
			toast.Show(i18n.Trf("云图床上传中 %d%%…", p), image.Rectangle{})
		}
	})
	if err != nil {
		toast.Show(i18n.Tr("云图床上传失败: ")+err.Error(), image.Rectangle{})
		return
	}
	link := cloud.FormatCopyLink(pubURL, cp.CopyFormat)
	winclip.SetTextAsync(link, winclip.WriteOptions{}, func(cerr error) {
		if cerr != nil {
			toast.Show(i18n.Tr("上传成功但复制链接失败: ")+cerr.Error(), image.Rectangle{})
			return
		}
		toast.Show(i18n.Tr("已上传云图床并复制链接"), image.Rectangle{})
	})
}
