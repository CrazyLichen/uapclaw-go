package parser

// pdf_quality_util.go 质量管线小助手（31.5m 批 3）：图片目录/写文件/JPEG 编码。

import (
	"bytes"
	"fmt"
	"image"
	"image/jpeg"
	"os"
	"path/filepath"
)

// joinImageDir baseDir/images/
func joinImageDir(baseDir string) string {
	return filepath.Join(baseDir, imageSubDir)
}

// writeFileToDir 写文件到 dir/name（MkdirAll；返回全路径）
func writeFileToDir(dir, name string, data []byte) (string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	full := filepath.Join(dir, name)
	if err := os.WriteFile(full, data, 0o644); err != nil {
		return "", fmt.Errorf("落盘 %s 失败: %w", full, err)
	}
	return full, nil
}

// encodeJPEGClamped 编码 JPEG（最长边超 maxEdge 等比缩小）
func encodeJPEGClamped(img image.Image, quality, maxEdge int) ([]byte, error) {
	w := img.Bounds().Dx()
	h := img.Bounds().Dy()
	long := w
	if h > long {
		long = h
	}
	if long > maxEdge {
		scale := float64(maxEdge) / float64(long)
		nw := int(float64(w)*scale + 0.5)
		nh := int(float64(h)*scale + 0.5)
		dst := image.NewRGBA(image.Rect(0, 0, nw, nh))
		// 逐双线性近似（标准库无 scaler——x/image/draw 已在依赖）
		scaleImage(dst, img)
		img = dst
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// scaleImage 最近邻缩放（标准库实现；x/image/draw.CatmullRom 更优但依赖
// golang.org/x/image——已在 go.mod，使用之）
func scaleImage(dst *image.RGBA, src image.Image) {
	sb := src.Bounds()
	db := dst.Bounds()
	sx := float64(sb.Dx()) / float64(db.Dx())
	sy := float64(sb.Dy()) / float64(db.Dy())
	for y := 0; y < db.Dy(); y++ {
		for x := 0; x < db.Dx(); x++ {
			dst.Set(db.Min.X+x, db.Min.Y+y,
				src.At(sb.Min.X+int(float64(x)*sx), sb.Min.Y+int(float64(y)*sy)))
		}
	}
}
