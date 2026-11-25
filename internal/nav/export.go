package nav

import (
	"fmt"
	"html"
	"io"
)

func writeExport(out io.Writer, library Library, display bool) {
	folders := make(map[string][]Folder)
	bookmarks := make(map[string][]Bookmark)
	for _, folder := range library.Folders {
		folders[folder.Parent] = append(folders[folder.Parent], folder)
	}
	for _, item := range library.Bookmarks {
		bookmarks[item.Folder] = append(bookmarks[item.Folder], item)
	}
	escape := html.EscapeString
	note := func(item Bookmark) string {
		if item.Note != "" {
			return ` data-note="` + escape(item.Note) + `"`
		}
		return ""
	}
	if !display {
		fmt.Fprintln(out, `<!DOCTYPE NETSCAPE-Bookmark-file-1>
<META HTTP-EQUIV="Content-Type" CONTENT="text/html; charset=UTF-8">
<TITLE>NavBarGo 书签</TITLE>
<H1>NavBarGo 书签</H1>
<DL><p>`)
		var writeList func(string)
		writeList = func(parent string) {
			for _, item := range bookmarks[parent] {
				icon := ""
				if item.Icon != "" {
					icon = ` ICON="` + escape(item.Icon) + `"`
				}
				fmt.Fprintf(out, "<DT><A HREF=\"%s\"%s%s>%s</A>\n", escape(item.URL), icon, note(item), escape(item.Title))
			}
			for _, folder := range folders[parent] {
				fmt.Fprintf(out, "<DT><H3 data-emoji=\"%s\">%s</H3>\n<DL><p>\n", escape(folder.Emoji), escape(folder.Name))
				writeList(folder.ID)
				fmt.Fprintln(out, "</DL><p>")
			}
		}
		writeList("")
		fmt.Fprintln(out, "</DL><p>")
		return
	}

	fmt.Fprint(out, `<!doctype html><html lang="zh-CN"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>NavBarGo 收藏</title><style>
body{font:16px system-ui,sans-serif;color:#262626;margin:2rem auto;max-width:75rem;padding:0 1rem}
h1,h2{margin:.7em 0 .45em}.folder h2{font-size:1.1rem}.folder .folder{border-left:1px solid #e5e5e5;padding-left:1rem;margin-top:1rem}
.card-grid{display:grid;grid-template-columns:repeat(auto-fill,minmax(min(100%,14rem),1fr));gap:.55rem}
.card{border:1px solid #e5e5e5;border-radius:.5rem;padding:.55rem;color:inherit;text-decoration:none;overflow-wrap:anywhere;display:flex;align-items:center;gap:.6rem}
.card:hover{border-color:#666}.card img{width:1.4rem;height:1.4rem;object-fit:contain}.favicon:empty{display:none}
</style></head><body><h1>NavBarGo 收藏</h1>`)
	var writeDisplay func(string, string, string, bool)
	writeDisplay = func(parent, name, emoji string, root bool) {
		class := "folder"
		marker := ""
		if root {
			class += " folder--root"
			marker = " data-navbargo-root"
		}
		fmt.Fprintf(out, `<section class="%s"%s><h2 class="folder-title"><span class="folder-mark">%s</span> <span class="folder-name">%s</span></h2><div class="card-grid">`,
			class, marker, escape(emoji), escape(name))
		for _, item := range bookmarks[parent] {
			image := ""
			if item.Icon != "" {
				image = `<img src="` + escape(item.Icon) + `" alt="" loading="lazy" referrerpolicy="no-referrer">`
			}
			fmt.Fprintf(out, `<a class="card" href="%s" target="_blank" rel="noopener noreferrer" data-title="%s"%s><span class="favicon">%s</span><strong class="card-title">%s</strong></a>`,
				escape(item.URL), escape(item.Title), note(item), image, escape(item.Title))
		}
		fmt.Fprint(out, `</div><div class="sub-folders">`)
		for _, folder := range folders[parent] {
			writeDisplay(folder.ID, folder.Name, folder.Emoji, false)
		}
		fmt.Fprint(out, "</div></section>")
	}
	writeDisplay("", "全部收藏", "", true)
	fmt.Fprintln(out, "</body></html>")
}
