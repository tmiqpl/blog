package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/tmiqpl/blog/internal/markdown"
	"github.com/tmiqpl/blog/internal/models"
)

// PostInput 是写入文章所需的字段集合。
type PostInput struct {
	Title     string
	Slug      string
	Summary   string
	Content   string
	Published bool
	CreatedAt time.Time
	Tags      []string
}

func (in *PostInput) prepare() error {
	in.Title = strings.TrimSpace(in.Title)
	if in.Title == "" {
		return errors.New("文章标题不能为空")
	}
	if in.Slug == "" {
		in.Slug = GenerateSlug(in.Title)
		if in.Slug == "" {
			return errors.New("无法从标题生成合法别名，请手动填写")
		}
	} else if !ValidSlug(in.Slug) {
		return fmt.Errorf("slug %q 不合法：只能包含中文、字母、数字、连字符和下划线", in.Slug)
	}
	if in.Summary == "" {
		in.Summary = markdown.Excerpt(in.Content, 120)
	}
	return nil
}

// CreatePost 只允许新增；并发时由数据库的唯一约束裁决。
func (s *Store) CreatePost(in PostInput) (int64, error) {
	id, _, err := s.savePost(in, false)
	return id, err
}

// UpsertPost 仅在显式提供 slug 时允许更新已有文章。
func (s *Store) UpsertPost(in PostInput) (int64, bool, error) {
	return s.savePost(in, in.Slug != "")
}

func (s *Store) savePost(in PostInput, allowUpdate bool) (int64, bool, error) {
	if err := in.prepare(); err != nil {
		return 0, false, err
	}

	tx, err := s.db.Begin()
	if err != nil {
		return 0, false, err
	}
	defer tx.Rollback()

	id, created, err := writePost(tx, in, allowUpdate)
	if err != nil {
		return 0, false, err
	}
	if err := tx.Commit(); err != nil {
		return 0, false, err
	}
	return id, created, nil
}

// ImportError 标出失败项和同批中冲突项的下标（没有冲突项时 Previous 为 -1）。
type ImportError struct {
	Index, Previous int
	Err             error
}

func (e *ImportError) Error() string { return e.Err.Error() }
func (e *ImportError) Unwrap() error { return e.Err }

// ImportPosts 原子导入。原始输入是否显式指定别名决定能否更新。
func (s *Store) ImportPosts(inputs []PostInput) ([]bool, error) {
	prepared := make([]PostInput, len(inputs))
	seen := make(map[string]int, len(inputs))
	for i, in := range inputs {
		if err := in.prepare(); err != nil {
			return nil, &ImportError{i, -1, err}
		}
		if j, ok := seen[in.Slug]; ok && (inputs[j].Slug == "" || inputs[i].Slug == "") {
			return nil, &ImportError{i, j, fmt.Errorf("自动生成的别名 %q 冲突，请手动指定不同的 slug", in.Slug)}
		}
		prepared[i] = in
		seen[in.Slug] = i
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	created := make([]bool, len(inputs))
	for i, in := range prepared {
		_, created[i], err = writePost(tx, in, inputs[i].Slug != "")
		if err != nil {
			return nil, &ImportError{i, -1, err}
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return created, nil
}

// writePost 接受已 prepare 的输入，文章与标签共享调用方的事务。
func writePost(tx *sql.Tx, in PostInput, allowUpdate bool) (int64, bool, error) {
	if in.CreatedAt.IsZero() {
		in.CreatedAt = time.Now()
	}
	var existingID int64
	isNew := true
	if allowUpdate {
		err := tx.QueryRow(`SELECT id FROM posts WHERE slug = ?`, in.Slug).Scan(&existingID)
		isNew = errors.Is(err, sql.ErrNoRows)
		if err != nil && !isNew {
			return 0, false, fmt.Errorf("查询已有文章失败: %w", err)
		}
	}

	published := 0
	if in.Published {
		published = 1
	}
	ts := in.CreatedAt.UTC().Format(timeLayout)

	var postID int64
	if isNew {
		err := tx.QueryRow(`INSERT INTO posts(title, slug, summary, content, published, created_at, updated_at)
			VALUES(?, ?, ?, ?, ?, ?, ?) ON CONFLICT(slug) DO NOTHING RETURNING id`,
			in.Title, in.Slug, in.Summary, in.Content, published, ts, ts).Scan(&postID)
		if errors.Is(err, sql.ErrNoRows) {
			return 0, false, fmt.Errorf("别名「%s」已被其他文章占用，请手动指定其他 slug", in.Slug)
		}
		if err != nil {
			return 0, false, fmt.Errorf("写入文章失败: %w", err)
		}
	} else {
		postID = existingID
		if _, err := tx.Exec(
			`UPDATE posts
			 SET title = ?, summary = ?, content = ?, published = ?, created_at = ?, updated_at = ?
			 WHERE id = ?`,
			in.Title, in.Summary, in.Content, published, ts, time.Now().UTC().Format(timeLayout), postID); err != nil {
			return 0, false, fmt.Errorf("更新文章失败: %w", err)
		}
	}

	// 重建标签关系
	if err := syncTags(tx, postID, in.Tags); err != nil {
		return 0, false, err
	}

	return postID, isNew, nil
}

// UpdatePostByID 按 ID 更新一篇文章并同步其标签关系。
//
// 与 UpsertPost 的区别在于定位方式：UpsertPost 按 slug 匹配，改了 slug 会变成新增；
// 这里按 id 定位，允许同时修改 slug。id 不存在时返回 ErrNotFound。
//
// 入参中为空 Summary 会自动截取摘要，为空的 CreatedAt 会被忽略（保留原有发布时间）。
func (s *Store) UpdatePostByID(id int64, in PostInput) error {
	if err := in.prepare(); err != nil {
		return err
	}

	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	published := 0
	if in.Published {
		published = 1
	}

	now := time.Now().UTC().Format(timeLayout)

	// CreatedAt 为零值时保留原有的发布时间，只刷新 updated_at。
	query := `UPDATE posts
	          SET title = ?, slug = ?, summary = ?, content = ?, published = ?, updated_at = ?
	          WHERE id = ?`
	args := []any{in.Title, in.Slug, in.Summary, in.Content, published, now, id}
	if !in.CreatedAt.IsZero() {
		query = `UPDATE posts
		         SET title = ?, slug = ?, summary = ?, content = ?, published = ?, created_at = ?, updated_at = ?
		         WHERE id = ?`
		args = []any{in.Title, in.Slug, in.Summary, in.Content, published,
			in.CreatedAt.UTC().Format(timeLayout), now, id}
	}

	res, err := tx.Exec(query, args...)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return fmt.Errorf("别名「%s」已被其他文章占用", in.Slug)
		}
		return fmt.Errorf("更新文章失败: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}

	if err := syncTags(tx, id, in.Tags); err != nil {
		return err
	}
	return tx.Commit()
}

// PostPatch 中 nil 表示不修改；非 nil 的空标签列表表示清空。
type PostPatch struct {
	Title, Slug, Content, Summary *string
	Published                     *bool
	Tags                          []string
}

// PatchPost 只写提交的字段，避免用先前读取的快照覆盖并发修改。
func (s *Store) PatchPost(id int64, patch PostPatch) (*models.Post, error) {
	fields := []string{"updated_at = ?"}
	args := []any{time.Now().UTC().Format(timeLayout)}
	set := func(field string, value any) { fields = append(fields, field+" = ?"); args = append(args, value) }
	if patch.Title != nil {
		title := strings.TrimSpace(*patch.Title)
		if title == "" {
			return nil, errors.New("标题不能为空")
		}
		set("title", title)
	}
	if patch.Slug != nil {
		slug := strings.TrimSpace(*patch.Slug)
		if !ValidSlug(slug) {
			return nil, fmt.Errorf("别名 %q 不合法", slug)
		}
		set("slug", slug)
	}
	if patch.Content != nil {
		if strings.TrimSpace(*patch.Content) == "" {
			return nil, errors.New("正文不能为空")
		}
		set("content", *patch.Content)
	}
	if patch.Published != nil {
		set("published", *patch.Published)
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if patch.Summary != nil {
		summary := strings.TrimSpace(*patch.Summary)
		if summary == "" {
			var body string
			if patch.Content != nil {
				body = *patch.Content
			} else if err := tx.QueryRow(`SELECT content FROM posts WHERE id=?`, id).Scan(&body); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					return nil, ErrNotFound
				}
				return nil, err
			}
			summary = markdown.Excerpt(body, 120)
		}
		set("summary", summary)
	}
	// 列名只来自上面的固定集合，用户数据全部通过参数绑定。
	res, err := tx.Exec(`UPDATE posts SET `+strings.Join(fields, ", ")+` WHERE id = ?`, append(args, id)...)
	if err != nil {
		if patch.Slug != nil && strings.Contains(err.Error(), "UNIQUE") {
			return nil, fmt.Errorf("别名「%s」已被其他文章占用", *patch.Slug)
		}
		return nil, err
	}
	if n, err := res.RowsAffected(); err != nil {
		return nil, err
	} else if n == 0 {
		return nil, ErrNotFound
	}
	if patch.Tags != nil {
		if err := syncTags(tx, id, patch.Tags); err != nil {
			return nil, err
		}
	}
	post, err := scanPost(tx.QueryRow(`SELECT `+postColumns+` FROM posts p WHERE p.id=?`, id))
	if err != nil {
		return nil, err
	}
	if err := attachTags(tx, []*models.Post{post}); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return post, nil
}

// syncTags 在事务内重建一篇文章的标签关系。
func syncTags(tx *sql.Tx, postID int64, names []string) error {
	if _, err := tx.Exec(`DELETE FROM post_tags WHERE post_id = ?`, postID); err != nil {
		return err
	}
	for _, name := range names {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		tagID, err := ensureTag(tx, name)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(
			`INSERT OR IGNORE INTO post_tags(post_id, tag_id) VALUES(?, ?)`, postID, tagID); err != nil {
			return err
		}
	}
	return nil
}

// DeletePost 按 slug 删除文章，返回是否确实删除了记录。
func (s *Store) DeletePost(slug string) (bool, error) {
	res, err := s.db.Exec(`DELETE FROM posts WHERE slug = ?`, slug)
	if err != nil {
		return false, fmt.Errorf("删除文章失败: %w", err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// AllPosts 返回全部文章（含未发布），供导出使用。
func (s *Store) AllPosts() ([]*models.Post, error) {
	rows, err := s.db.Query(
		`SELECT ` + postColumns + ` FROM posts p ORDER BY p.created_at ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	posts, err := collectPosts(rows)
	if err != nil {
		return nil, err
	}
	return posts, s.attachTags(posts)
}

// ensureTag 按名称取得标签 ID，不存在则创建。
func ensureTag(tx *sql.Tx, name string) (int64, error) {
	slug := Slugify(name)

	var id int64
	err := tx.QueryRow(`SELECT id FROM tags WHERE slug = ? OR name = ?`, slug, name).Scan(&id)
	if err == nil {
		return id, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}

	res, err := tx.Exec(`INSERT INTO tags(name, slug) VALUES(?, ?)`, name, slug)
	if err != nil {
		return 0, fmt.Errorf("创建标签 %q 失败: %w", name, err)
	}
	return res.LastInsertId()
}
