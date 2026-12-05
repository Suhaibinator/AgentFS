package gh

// Owner: G1 (pr-read). GraphQL response fixtures copied verbatim from GitHub
// CLI v2.106.1 (MIT License, Copyright (c) 2019 GitHub Inc.,
// github.com/cli/cli pkg/cmd/pr/{list,view,status,checks}/fixtures), keyed
// by "DIR/FILE".

var ghPRFixtures = map[string]string{
	"list/prList.json": `{
  "data": {
    "repository": {
      "pullRequests": {
        "totalCount": 3,
        "nodes": [
          {
            "number": 32,
            "title": "New feature",
            "url": "https://github.com/monalisa/hello/pull/32",
            "createdAt": "2022-08-24T20:01:12Z",
            "headRefName": "feature",
            "state": "OPEN",
            "isDraft": true
          },
          {
            "number": 29,
            "title": "Fixed bad bug",
            "url": "https://github.com/monalisa/hello/pull/29",
            "createdAt": "2022-07-20T19:01:12Z",
            "headRefName": "bug-fix",
            "state": "OPEN",
            "isDraft": false,
            "isCrossRepository": true,
            "headRepositoryOwner": {
              "login": "hubot"
            }
          },
          {
            "number": 28,
            "state": "MERGED",
            "isDraft": false,
            "title": "Improve documentation",
            "createdAt": "2020-01-26T19:01:12Z",
            "url": "https://github.com/monalisa/hello/pull/28",
            "headRefName": "docs"
          }
        ],
        "pageInfo": {
          "hasNextPage": false,
          "endCursor": ""
        }
      }
    }
  }
}
`,
	"list/prListWithDuplicates.json": `{
  "data": {
    "repository": {
      "pullRequests": {
        "nodes": [
          {
            "number": 32,
            "title": "New feature",
            "url": "https://github.com/monalisa/hello/pull/32",
            "headRefName": "feature"
          },
          {
            "number": 32,
            "title": "New feature",
            "url": "https://github.com/monalisa/hello/pull/32",
            "headRefName": "feature"
          },
          {
            "number": 29,
            "title": "Fixed bad bug",
            "url": "https://github.com/monalisa/hello/pull/29",
            "headRefName": "bug-fix",
            "isCrossRepository": true,
            "headRepositoryOwner": {
              "login": "hubot"
            }
          },
          {
            "node": {
              "number": 28,
              "title": "Improve documentation",
              "url": "https://github.com/monalisa/hello/pull/28",
              "headRefName": "docs"
            }
          }
        ],
        "pageInfo": {
          "hasNextPage": false,
          "endCursor": ""
        }
      }
    }
  }
}
`,
	"view/prViewPreview.json": `{
  "data": {
    "repository": {
      "pullRequest": {
        "number": 12,
        "title": "Blueberries are from a fork",
        "state": "OPEN",
        "body": "**blueberries taste good**",
        "url": "https://github.com/OWNER/REPO/pull/12",
        "author": {
          "login": "nobody"
        },
        "additions": 100,
        "deletions": 10,
        "assignees": {
          "nodes": [],
          "totalcount": 0
        },
        "labels": {
          "nodes": [],
          "totalcount": 0
        },
        "projectcards": {
          "nodes": [],
          "totalcount": 0
        },
        "milestone": {
          "title": ""
        },
        "commits": {
          "totalCount": 12
        },
        "baseRefName": "master",
        "headRefName": "blueberries",
        "headRepositoryOwner": {
          "login": "hubot"
        },
        "isCrossRepository": true,
        "isDraft": false
      }
    }
  }
}
`,
	"view/prViewPreviewClosedState.json": `{
  "data": {
    "repository": {
      "pullRequest": {
        "number": 12,
        "title": "Blueberries are from a fork",
        "state": "CLOSED",
        "body": "**blueberries taste good**",
        "url": "https://github.com/OWNER/REPO/pull/12",
        "author": {
          "login": "nobody"
        },
        "additions": 100,
        "deletions": 10,
        "commits": {
          "totalCount": 12
        },
        "baseRefName": "master",
        "headRefName": "blueberries",
        "headRepositoryOwner": {
          "login": "hubot"
        },
        "isCrossRepository": true
      }
    }
  }
}
`,
	"view/prViewPreviewDraftState.json": `{
  "data": {
    "repository": {
      "pullRequest": {
        "number": 12,
        "title": "Blueberries are from a fork",
        "state": "OPEN",
        "body": "**blueberries taste good**",
        "url": "https://github.com/OWNER/REPO/pull/12",
        "author": {
          "login": "nobody"
        },
        "commits": {
          "totalCount": 12
        },
        "additions": 100,
        "deletions": 10,
        "baseRefName": "master",
        "headRefName": "blueberries",
        "headRepositoryOwner": {
          "login": "hubot"
        },
        "isCrossRepository": true,
        "isDraft": true
      }
    }
  }
}
`,
	"view/prViewPreviewMergedState.json": `{
  "data": {
    "repository": {
      "pullRequest": {
        "number": 12,
        "title": "Blueberries are from a fork",
        "state": "MERGED",
        "body": "**blueberries taste good**",
        "url": "https://github.com/OWNER/REPO/pull/12",
        "author": {
          "login": "nobody"
        },
        "commits": {
          "totalCount": 12
        },
        "additions": 100,
        "deletions": 10,
        "baseRefName": "master",
        "headRefName": "blueberries",
        "headRepositoryOwner": {
          "login": "hubot"
        },
        "isCrossRepository": true
      }
    }
  }
}
`,
	"view/prViewPreviewWithMetadataByNumber.json": `{
  "data": {
    "repository": {
      "pullRequest": {
        "number": 12,
        "title": "Blueberries are from a fork",
        "state": "OPEN",
        "body": "**blueberries taste good**",
        "url": "https://github.com/OWNER/REPO/pull/12",
        "author": {
          "login": "nobody"
        },
        "additions": 100,
        "deletions": 10,
        "reviewRequests": {
            "nodes": [
                {
                    "requestedReviewer": {
                        "__typename": "User",
                        "login": "1"
                    }
                }
            ],
            "totalcount": 1
        },
        "assignees": {
          "nodes": [
            {
              "login": "marseilles"
            },
            {
              "login": "monaco"
            }
          ],
          "totalcount": 2
        },
        "labels": {
          "nodes": [
            {
              "name": "Closed: Won't Fix"
            },
            {
              "name": "Status: In Progress"
            },
            {
              "name": "Type: Bug"
            },
            {
              "name": "help wanted"
            },
            {
              "name": "Closed: Duplicate"
            }
          ],
          "totalcount": 5
        },
        "projectitems": {
          "totalCount": 2,
          "nodes": [
            {
              "id": "NO_STATUS_ITEM",
              "project": {
                "id": "PROJECT1",
                "title": "v2 Project 1"
              },
              "status": {
                "optionId": "",
                "name": ""
              }
            },
            {
              "id": "DONE_STATUS_ITEM",
              "project": {
                "id": "PROJECT2",
                "title": "v2 Project 2"
              },
              "status": {
                "optionId": "PROJECTITEMFIELD1",
                "name": "Done"
              }
            }
          ]
        },
        "projectcards": {
          "nodes": [
            {
              "project": {
                "name": "Project 1"
              },
              "column": {
                "name": "column A"
              }
            },
            {
              "project": {
                "name": "Project 2"
              },
              "column": {
                "name": "column B"
              }
            },
            {
              "project": {
                "name": "Project 3"
              },
              "column": {
                "name": "column C"
              }
            },
            {
              "project": {
                "name": "Project 4"
              },
              "column": {
                "name": ""
              }
            }
          ],
          "totalcount": 3
        },
        "milestone": {
          "title": "uluru"
        },
        "commits": {
          "totalCount": 12
        },
        "baseRefName": "master",
        "headRefName": "blueberries",
        "headRepositoryOwner": {
          "login": "hubot"
        },
        "isCrossRepository": true,
        "isDraft": false
      }
    }
  }
}
`,
	"view/prViewPreviewWithReviewersByNumber.json": `{
  "data": {
    "repository": {
      "pullRequest": {
        "number": 12,
        "title": "Blueberries are from a fork",
        "state": "OPEN",
        "body": "**blueberries taste good**",
        "url": "https://github.com/OWNER/REPO/pull/12",
        "author": {
          "login": "nobody"
        },
        "additions": 100,
        "deletions": 10,
        "reviewRequests": {
          "nodes": [
            {
              "requestedReviewer": {
                "__typename": "user",
                "login": "123"
              }
            },
            {
              "requestedReviewer": {
                "__typename": "Team",
                "name": "Team 1",
                "slug": "team-1",
                "organization": {"login": "my-org"}
              }
            },
            {
              "requestedReviewer": {
                "__typename": "user",
                "login": "abc"
              }
            }
          ],
          "totalcount": 1
        },
        "assignees": {
          "nodes": [],
          "totalcount": 0
        },
        "labels": {
          "nodes": [],
          "totalcount": 0
        },
        "projectcards": {
          "nodes": [],
          "totalcount": 0
        },
        "milestone": {},
        "participants": {
          "nodes": [
            {
              "login": "marseilles"
            }
          ],
          "totalcount": 1
        },
        "commits": {
          "totalCount": 12
        },
        "baseRefName": "master",
        "headRefName": "blueberries",
        "headRepositoryOwner": {
          "login": "hubot"
        },
        "isCrossRepository": true,
        "isDraft": false
      }
    }
  }
}
`,
	"view/prViewPreviewManyReviews.json": `{
  "data": {
    "repository": {
      "pullRequest": {
        "reviews": {
          "nodes": [
            {
              "author": {
                "login": "123"
              },
              "state": "COMMENTED"
            },
            {
              "author": {
                "login": "def"
              },
              "state": "CHANGES_REQUESTED"
            },
            {
              "author": {
                "login": "abc"
              },
              "state": "APPROVED"
            },
            {
              "author": {
                "login": "DEF"
              },
              "state": "COMMENTED"
            },
            {
              "author": {
                "login": "xyz"
              },
              "state": "APPROVED"
            },
            {
              "author": {
                "login": ""
              },
              "state": "APPROVED"
            },
            {
              "author": {
                "login": "hubot"
              },
              "state": "CHANGES_REQUESTED"
            },
            {
              "author": {
                "login": "hubot"
              },
              "state": "DISMISSED"
            },
            {
              "author": {
                "login": "monalisa"
              },
              "state": "PENDING"
            }
          ],
          "totalCount": 9
        }
      }
    }
  }
}
`,
	"view/prViewPreviewWithAutoMergeEnabled.json": `{
  "data": {
    "repository": {
      "pullRequest": {
        "number": 12,
        "title": "Blueberries are from a fork",
        "state": "OPEN",
        "body": "**blueberries taste good**",
        "url": "https://github.com/OWNER/REPO/pull/12",
        "author": {
          "login": "nobody"
        },
        "autoMergeRequest": {
          "authorEmail": null,
          "commitBody": null,
          "commitHeadline": null,
          "mergeMethod": "SQUASH",
          "enabledAt": "2020-08-27T19:00:12Z",
          "enabledBy": {
            "login": "hubot"
          }
        },
        "additions": 100,
        "deletions": 10,
        "reviewRequests": {
            "nodes": [],
            "totalcount": 0
        },
        "assignees": {
          "nodes": [],
          "totalcount": 0
        },
        "labels": {
          "nodes": [],
          "totalcount": 0
        },
        "projectcards": {
          "nodes": [],
          "totalcount": 0
        },
        "milestone": {},
        "commits": {
          "totalCount": 12
        },
        "baseRefName": "master",
        "headRefName": "blueberries",
        "headRepositoryOwner": {
          "login": "hubot"
        },
        "isCrossRepository": true,
        "isDraft": false
      }
    }
  }
}
`,
	"view/prViewPreviewWithNilProject.json": `{
  "data": {
    "repository": {
      "pullRequest": {
        "number": 12,
        "title": "Blueberries are from a fork",
        "state": "MERGED",
        "body": "**blueberries taste good**",
        "url": "https://github.com/OWNER/REPO/pull/12",
        "author": {
          "login": "nobody"
        },
        "commits": {
          "totalCount": 12
        },
        "additions": 100,
        "deletions": 10,
        "baseRefName": "master",
        "headRefName": "blueberries",
        "headRepositoryOwner": {
          "login": "hubot"
        },
        "projectCards": {
          "nodes": [
            null
          ],
          "totalCount": 1
        },
        "isCrossRepository": true
      }
    }
  }
}
`,
	"view/prViewPreviewSingleComment.json": `{
  "data": {
    "repository": {
      "pullRequest": {
        "number": 12,
        "title": "some title",
        "state": "OPEN",
        "body": "some body",
        "url": "https://github.com/OWNER/REPO/pull/12",
        "author": {
          "login": "nobody"
        },
        "additions": 100,
        "deletions": 10,
        "assignees": {
          "nodes": [],
          "totalcount": 0
        },
        "labels": {
          "nodes": [],
          "totalcount": 0
        },
        "projectcards": {
          "nodes": [],
          "totalcount": 0
        },
        "milestone": {
          "title": ""
        },
        "commits": {
          "totalCount": 12
        },
        "baseRefName": "master",
        "headRefName": "blueberries",
        "headRepositoryOwner": {
          "login": "hubot"
        },
        "isCrossRepository": true,
        "isDraft": false,
        "reactionGroups": [
          {
            "content": "CONFUSED",
            "users": {
              "totalCount": 1
            }
          },
          {
            "content": "EYES",
            "users": {
              "totalCount": 2
            }
          },
          {
            "content": "HEART",
            "users": {
              "totalCount": 3
            }
          },
          {
            "content": "HOORAY",
            "users": {
              "totalCount": 0
            }
          },
          {
            "content": "LAUGH",
            "users": {
              "totalCount": 0
            }
          },
          {
            "content": "ROCKET",
            "users": {
              "totalCount": 0
            }
          },
          {
            "content": "THUMBS_DOWN",
            "users": {
              "totalCount": 0
            }
          },
          {
            "content": "THUMBS_UP",
            "users": {
              "totalCount": 0
            }
          }
        ],
        "comments": {
          "nodes": [
            {
              "author": {
                "login": "marseilles"
              },
              "authorAssociation": "COLLABORATOR",
              "body": "Comment 5",
              "createdAt": "2020-01-09T12:00:00Z",
              "includesCreatedEdit": false,
              "reactionGroups": [
                {
                  "content": "CONFUSED",
                  "users": {
                    "totalCount": 0
                  }
                },
                {
                  "content": "EYES",
                  "users": {
                    "totalCount": 0
                  }
                },
                {
                  "content": "HEART",
                  "users": {
                    "totalCount": 0
                  }
                },
                {
                  "content": "HOORAY",
                  "users": {
                    "totalCount": 4
                  }
                },
                {
                  "content": "LAUGH",
                  "users": {
                    "totalCount": 5
                  }
                },
                {
                  "content": "ROCKET",
                  "users": {
                    "totalCount": 6
                  }
                },
                {
                  "content": "THUMBS_DOWN",
                  "users": {
                    "totalCount": 0
                  }
                },
                {
                  "content": "THUMBS_UP",
                  "users": {
                    "totalCount": 0
                  }
                }
              ]
            }
          ],
          "totalCount": 6
        }
      }
    }
  }
}
`,
	"view/prViewPreviewReviews.json": `{
  "data": {
    "repository": {
      "pullRequest": {
        "reviews": {
          "nodes": [
            {
              "author": {
                "login": "sam"
              },
              "authorAssociation": "NONE",
              "body": "Review 1",
              "submittedAt": "2020-01-02T12:00:00Z",
              "includesCreatedEdit": false,
              "reactionGroups": [
                {
                  "content": "CONFUSED",
                  "users": {
                    "totalCount": 0
                  }
                },
                {
                  "content": "EYES",
                  "users": {
                    "totalCount": 0
                  }
                },
                {
                  "content": "HEART",
                  "users": {
                    "totalCount": 0
                  }
                },
                {
                  "content": "HOORAY",
                  "users": {
                    "totalCount": 0
                  }
                },
                {
                  "content": "LAUGH",
                  "users": {
                    "totalCount": 0
                  }
                },
                {
                  "content": "ROCKET",
                  "users": {
                    "totalCount": 0
                  }
                },
                {
                  "content": "THUMBS_DOWN",
                  "users": {
                    "totalCount": 1
                  }
                },
                {
                  "content": "THUMBS_UP",
                  "users": {
                    "totalCount": 1
                  }
                }
              ],
              "state": "COMMENTED",
              "url": "https://github.com/OWNER/REPO/pull/12#pullrequestreview-1"
            },
            {
              "author": {
                "login": "matt"
              },
              "authorAssociation": "OWNER",
              "body": "Review 2",
              "submittedAt": "2020-01-04T12:00:00Z",
              "includesCreatedEdit": false,
              "reactionGroups": [
                {
                  "content": "CONFUSED",
                  "users": {
                    "totalCount": 1
                  }
                },
                {
                  "content": "EYES",
                  "users": {
                    "totalCount": 1
                  }
                },
                {
                  "content": "HEART",
                  "users": {
                    "totalCount": 0
                  }
                },
                {
                  "content": "HOORAY",
                  "users": {
                    "totalCount": 0
                  }
                },
                {
                  "content": "LAUGH",
                  "users": {
                    "totalCount": 0
                  }
                },
                {
                  "content": "ROCKET",
                  "users": {
                    "totalCount": 0
                  }
                },
                {
                  "content": "THUMBS_DOWN",
                  "users": {
                    "totalCount": 0
                  }
                },
                {
                  "content": "THUMBS_UP",
                  "users": {
                    "totalCount": 0
                  }
                }
              ],
              "state": "CHANGES_REQUESTED",
              "url": "https://github.com/OWNER/REPO/pull/12#pullrequestreview-2"
            },
            {
              "author": {
                "login": "leah"
              },
              "authorAssociation": "MEMBER",
              "body": "Review 3",
              "submittedAt": "2020-01-06T12:00:00Z",
              "includesCreatedEdit": true,
              "reactionGroups": [
                {
                  "content": "CONFUSED",
                  "users": {
                    "totalCount": 0
                  }
                },
                {
                  "content": "EYES",
                  "users": {
                    "totalCount": 0
                  }
                },
                {
                  "content": "HEART",
                  "users": {
                    "totalCount": 0
                  }
                },
                {
                  "content": "HOORAY",
                  "users": {
                    "totalCount": 0
                  }
                },
                {
                  "content": "LAUGH",
                  "users": {
                    "totalCount": 0
                  }
                },
                {
                  "content": "ROCKET",
                  "users": {
                    "totalCount": 0
                  }
                },
                {
                  "content": "THUMBS_DOWN",
                  "users": {
                    "totalCount": 0
                  }
                },
                {
                  "content": "THUMBS_UP",
                  "users": {
                    "totalCount": 0
                  }
                }
              ],
              "state": "APPROVED",
              "url": "https://github.com/OWNER/REPO/pull/12#pullrequestreview-3"
            },
            {
              "author": {
                "login": "louise"
              },
              "authorAssociation": "NONE",
              "body": "Review 4",
              "submittedAt": "2020-01-08T12:00:00Z",
              "includesCreatedEdit": false,
              "reactionGroups": [
                {
                  "content": "CONFUSED",
                  "users": {
                    "totalCount": 0
                  }
                },
                {
                  "content": "EYES",
                  "users": {
                    "totalCount": 0
                  }
                },
                {
                  "content": "HEART",
                  "users": {
                    "totalCount": 0
                  }
                },
                {
                  "content": "HOORAY",
                  "users": {
                    "totalCount": 0
                  }
                },
                {
                  "content": "LAUGH",
                  "users": {
                    "totalCount": 0
                  }
                },
                {
                  "content": "ROCKET",
                  "users": {
                    "totalCount": 0
                  }
                },
                {
                  "content": "THUMBS_DOWN",
                  "users": {
                    "totalCount": 0
                  }
                },
                {
                  "content": "THUMBS_UP",
                  "users": {
                    "totalCount": 0
                  }
                }
              ],
              "state": "DISMISSED",
              "url": "https://github.com/OWNER/REPO/pull/12#pullrequestreview-4"
            },
            {
              "author": {
                "login": "david"
              },
              "authorAssociation": "NONE",
              "body": "Review 5",
              "submittedAt": "2020-01-10T12:00:00Z",
              "includesCreatedEdit": false,
              "reactionGroups": [
                {
                  "content": "CONFUSED",
                  "users": {
                    "totalCount": 0
                  }
                },
                {
                  "content": "EYES",
                  "users": {
                    "totalCount": 0
                  }
                },
                {
                  "content": "HEART",
                  "users": {
                    "totalCount": 0
                  }
                },
                {
                  "content": "HOORAY",
                  "users": {
                    "totalCount": 0
                  }
                },
                {
                  "content": "LAUGH",
                  "users": {
                    "totalCount": 0
                  }
                },
                {
                  "content": "ROCKET",
                  "users": {
                    "totalCount": 0
                  }
                },
                {
                  "content": "THUMBS_DOWN",
                  "users": {
                    "totalCount": 0
                  }
                },
                {
                  "content": "THUMBS_UP",
                  "users": {
                    "totalCount": 0
                  }
                }
              ],
              "state": "PENDING",
              "url": "https://github.com/OWNER/REPO/pull/12#pullrequestreview-5"
            }
          ],
          "totalCount": 5
        }
      }
    }
  }
}
`,
	"view/prViewPreviewFullComments.json": `{
  "data": {
    "repository": {
      "pullRequest": {
        "comments": {
          "nodes": [
            {
              "author": {
                "login": "monalisa"
              },
              "authorAssociation": "NONE",
              "body": "Comment 1",
              "createdAt": "2020-01-01T12:00:00Z",
              "includesCreatedEdit": true,
              "reactionGroups": [
                {
                  "content": "CONFUSED",
                  "users": {
                    "totalCount": 1
                  }
                },
                {
                  "content": "EYES",
                  "users": {
                    "totalCount": 2
                  }
                },
                {
                  "content": "HEART",
                  "users": {
                    "totalCount": 3
                  }
                },
                {
                  "content": "HOORAY",
                  "users": {
                    "totalCount": 4
                  }
                },
                {
                  "content": "LAUGH",
                  "users": {
                    "totalCount": 5
                  }
                },
                {
                  "content": "ROCKET",
                  "users": {
                    "totalCount": 6
                  }
                },
                {
                  "content": "THUMBS_DOWN",
                  "users": {
                    "totalCount": 7
                  }
                },
                {
                  "content": "THUMBS_UP",
                  "users": {
                    "totalCount": 8
                  }
                }
              ]
            },
            {
              "author": {
                "login": "johnnytest"
              },
              "authorAssociation": "CONTRIBUTOR",
              "body": "Comment 2",
              "createdAt": "2020-01-03T12:00:00Z",
              "includesCreatedEdit": false,
              "reactionGroups": [
                {
                  "content": "CONFUSED",
                  "users": {
                    "totalCount": 0
                  }
                },
                {
                  "content": "EYES",
                  "users": {
                    "totalCount": 0
                  }
                },
                {
                  "content": "HEART",
                  "users": {
                    "totalCount": 0
                  }
                },
                {
                  "content": "HOORAY",
                  "users": {
                    "totalCount": 0
                  }
                },
                {
                  "content": "LAUGH",
                  "users": {
                    "totalCount": 0
                  }
                },
                {
                  "content": "ROCKET",
                  "users": {
                    "totalCount": 0
                  }
                },
                {
                  "content": "THUMBS_DOWN",
                  "users": {
                    "totalCount": 0
                  }
                },
                {
                  "content": "THUMBS_UP",
                  "users": {
                    "totalCount": 0
                  }
                }
              ]
            },
            {
              "author": {
                "login": "elvisp"
              },
              "authorAssociation": "MEMBER",
              "body": "Comment 3",
              "createdAt": "2020-01-05T12:00:00Z",
              "includesCreatedEdit": false,
              "reactionGroups": [
                {
                  "content": "CONFUSED",
                  "users": {
                    "totalCount": 0
                  }
                },
                {
                  "content": "EYES",
                  "users": {
                    "totalCount": 0
                  }
                },
                {
                  "content": "HEART",
                  "users": {
                    "totalCount": 0
                  }
                },
                {
                  "content": "HOORAY",
                  "users": {
                    "totalCount": 0
                  }
                },
                {
                  "content": "LAUGH",
                  "users": {
                    "totalCount": 0
                  }
                },
                {
                  "content": "ROCKET",
                  "users": {
                    "totalCount": 0
                  }
                },
                {
                  "content": "THUMBS_DOWN",
                  "users": {
                    "totalCount": 0
                  }
                },
                {
                  "content": "THUMBS_UP",
                  "users": {
                    "totalCount": 0
                  }
                }
              ]
            },
            {
              "author": {
                "login": "loislane"
              },
              "authorAssociation": "OWNER",
              "body": "Comment 4",
              "createdAt": "2020-01-07T12:00:00Z",
              "includesCreatedEdit": false,
              "reactionGroups": [
                {
                  "content": "CONFUSED",
                  "users": {
                    "totalCount": 0
                  }
                },
                {
                  "content": "EYES",
                  "users": {
                    "totalCount": 0
                  }
                },
                {
                  "content": "HEART",
                  "users": {
                    "totalCount": 0
                  }
                },
                {
                  "content": "HOORAY",
                  "users": {
                    "totalCount": 0
                  }
                },
                {
                  "content": "LAUGH",
                  "users": {
                    "totalCount": 0
                  }
                },
                {
                  "content": "ROCKET",
                  "users": {
                    "totalCount": 0
                  }
                },
                {
                  "content": "THUMBS_DOWN",
                  "users": {
                    "totalCount": 0
                  }
                },
                {
                  "content": "THUMBS_UP",
                  "users": {
                    "totalCount": 0
                  }
                }
              ]
            },
            {
              "author": {
                "login": "sam-spam"
              },
              "authorAssociation": "NONE",
              "body": "Spam comment",
              "createdAt": "2020-01-09T12:00:00Z",
              "includesCreatedEdit": true,
              "isMinimized": true,
              "minimizedReason": "spam",
              "reactionGroups": []
            },
            {
              "author": {
                "login": "marseilles"
              },
              "authorAssociation": "COLLABORATOR",
              "body": "Comment 5",
              "createdAt": "2020-01-09T12:00:00Z",
              "includesCreatedEdit": false,
              "reactionGroups": [
                {
                  "content": "CONFUSED",
                  "users": {
                    "totalCount": 0
                  }
                },
                {
                  "content": "EYES",
                  "users": {
                    "totalCount": 0
                  }
                },
                {
                  "content": "HEART",
                  "users": {
                    "totalCount": 0
                  }
                },
                {
                  "content": "HOORAY",
                  "users": {
                    "totalCount": 0
                  }
                },
                {
                  "content": "LAUGH",
                  "users": {
                    "totalCount": 0
                  }
                },
                {
                  "content": "ROCKET",
                  "users": {
                    "totalCount": 0
                  }
                },
                {
                  "content": "THUMBS_DOWN",
                  "users": {
                    "totalCount": 0
                  }
                },
                {
                  "content": "THUMBS_UP",
                  "users": {
                    "totalCount": 0
                  }
                }
              ]
            }
          ],
          "totalCount": 6
        }
      }
    }
  }
}
`,
	"status/prStatus.json": `{
  "data": {
    "repository": {
      "pullRequests": {
        "totalCount": 1,
        "edges": [
          {
            "node": {
              "number": 10,
              "title": "Blueberries are a good fruit",
              "state": "OPEN",
              "url": "https://github.com/cli/cli/pull/10",
              "headRefName": "blueberries",
              "isDraft": false,
              "headRepositoryOwner": {
                "login": "OWNER"
              },
              "isCrossRepository": false,
              "autoMergeRequest": null
            }
          }
        ]
      }
    },
    "viewerCreated": {
      "totalCount": 1,
      "edges": [
        {
          "node": {
            "number": 8,
            "title": "Strawberries are not actually berries",
            "state": "OPEN",
            "url": "https://github.com/cli/cli/pull/8",
            "headRefName": "strawberries",
            "isDraft": false,
            "autoMergeRequest": null
          }
        }
      ]
    },
    "reviewRequested": {
      "totalCount": 2,
      "edges": [
        {
          "node": {
            "number": 9,
            "title": "Apples are tasty",
            "state": "OPEN",
            "url": "https://github.com/cli/cli/pull/9",
            "headRefName": "apples",
            "isDraft": false,
            "autoMergeRequest": {
              "authorEmail": null,
              "commitBody": null,
              "commitHeadline": null,
              "mergeMethod": "SQUASH",
              "enabledAt": "2020-08-27T19:00:12Z",
              "enabledBy": {
                "login": "hubot"
              }
            }
          } }, {
          "node": {
            "number": 11,
            "title": "Figs are my favorite",
            "state": "OPEN",
            "url": "https://github.com/cli/cli/pull/1",
            "headRefName": "figs",
            "isDraft": true,
            "autoMergeRequest": null
          }
        }
      ]
    }
  }
}
`,
	"status/prStatusChecks.json": `{
  "data": {
    "repository": {
      "pullRequests": {
        "totalCount": 0,
        "edges": []
      }
    },
    "viewerCreated": {
      "totalCount": 4,
      "edges": [
        {
          "node": {
            "number": 8,
            "title": "Strawberries are not actually berries",
            "state": "OPEN",
            "url": "https://github.com/cli/cli/pull/8",
            "headRefName": "strawberries",
            "mergeable": "UNKNOWN",
            "reviewDecision": "CHANGES_REQUESTED",
            "statusCheckRollup": {
              "nodes": [
                {
                  "commit": {
                    "statusCheckRollup": {
                      "contexts": {
                        "nodes": [
                          {
                            "__typeName": "StatusContext",
                            "state": "SUCCESS"
                          }
                        ]
                      }
                    }
                  }
                }
              ]
            }
          }
        },
        {
          "node": {
            "number": 7,
            "title": "Bananas are berries",
            "state": "OPEN",
            "url": "https://github.com/cli/cli/pull/7",
            "headRefName": "banananana",
            "reviewDecision": "APPROVED",
            "baseRef": {
              "branchProtectionRule": {
                "requiredApprovingReviewCount": 0
              }
            },
            "latestReviews": {
              "nodes": [
                {
                  "author": {
                    "login": "bob"
                  },
                  "state": "APPROVED"
                },
                {
                  "author": {
                    "login": "stella"
                  },
                  "state": "CHANGES_REQUESTED"
                },
                {
                  "author": {
                    "login": "alice"
                  },
                  "state": "APPROVED"
                }
              ]
            },
            "statusCheckRollup": {
              "nodes": [
                {
                  "commit": {
                    "statusCheckRollup": {
                      "contexts": {
                        "nodes": [
                          {
                            "__typeName": "CheckRun",
                            "status": "IN_PROGRESS",
                            "conclusion": ""
                          }
                        ]
                      }
                    }
                  }
                }
              ]
            }
          }
        },
        {
          "node": {
            "number": 6,
            "title": "Avocado is probably not a berry",
            "state": "OPEN",
            "url": "https://github.com/cli/cli/pull/6",
            "headRefName": "avo",
            "mergeable": "MERGEABLE",
            "reviewDecision": "REVIEW_REQUIRED",
            "statusCheckRollup": {
              "nodes": [
                {
                  "commit": {
                    "statusCheckRollup": {
                      "contexts": {
                        "nodes": [
                          {
                            "__typeName": "CheckRun",
                            "status": "IN_PROGRESS",
                            "conclusion": ""
                          },
                          {
                            "__typeName": "StatusContext",
                            "state": "FAILURE"
                          },
                          {
                            "__typeName": "CheckRun",
                            "status": "COMPLETED",
                            "conclusion": "NEUTRAL"
                          }
                        ]
                      }
                    }
                  }
                }
              ]
            }
          }
        },
        {
          "node": {
            "number": 5,
            "title": "Why can't berries get along?",
            "state": "OPEN",
            "url": "https://github.com/cli/cli/pull/5",
            "headRefName": "strawberries",
            "mergeable": "CONFLICTING",
            "statusCheckRollup": {
              "nodes": [
                {
                  "commit": {
                    "statusCheckRollup": {
                      "contexts": {
                        "nodes": [
                          {
                            "__typeName": "StatusContext",
                            "state": "SUCCESS"
                          }
                        ]
                      }
                    }
                  }
                }
              ]
            }
          }
        }
      ]
    },
    "reviewRequested": {
      "totalCount": 0,
      "edges": []
    }
  }
}
`,
	"status/prStatusCurrentBranch.json": `{
  "data": {
    "repository": {
      "pullRequests": {
        "totalCount": 3,
        "edges": [
          {
            "node": {
              "number": 10,
              "title": "Blueberries are certainly a good fruit",
              "state": "OPEN",
              "url": "https://github.com/PARENT/REPO/pull/10",
              "headRefName": "blueberries",
              "isDraft": false,
              "headRepositoryOwner": {
                "login": "OWNER"
              },
              "isCrossRepository": false
            }
          },
          {
            "node": {
              "number": 9,
              "title": "Blueberries are a good fruit",
              "state": "MERGED",
              "url": "https://github.com/PARENT/REPO/pull/9",
              "headRefName": "blueberries",
              "isDraft": false,
              "headRepositoryOwner": {
                "login": "OWNER"
              },
              "isCrossRepository": false
            }
          },
          {
            "node": {
              "number": 8,
              "title": "Blueberries are probably a good fruit",
              "state": "CLOSED",
              "url": "https://github.com/PARENT/REPO/pull/8",
              "headRefName": "blueberries",
              "isDraft": false,
              "headRepositoryOwner": {
                "login": "OWNER"
              },
              "isCrossRepository": false
            }
          }
        ]
      }
    },
    "viewerCreated": {
      "totalCount": 0,
      "edges": []
    },
    "reviewRequested": {
      "totalCount": 0,
      "edges": []
    }
  }
}
`,
	"status/prStatusCurrentBranchClosed.json": `{
  "data": {
    "repository": {
      "defaultBranchRef": { "name": "master" },
      "pullRequests": {
        "totalCount": 1,
        "edges": [
          {
            "node": {
              "number": 8,
              "title": "Blueberries are a good fruit",
              "state": "CLOSED",
              "url": "https://github.com/cli/cli/pull/8",
              "headRefName": "blueberries",
              "reviewDecision": "CHANGES_REQUESTED"
            }
          }
        ]
      }
    },
    "viewerCreated": {
      "totalCount": 0,
      "edges": []
    },
    "reviewRequested": {
      "totalCount": 0,
      "edges": []
    }
  }
}
`,
	"status/prStatusCurrentBranchClosedOnDefaultBranch.json": `{
  "data": {
    "repository": {
      "defaultBranchRef": { "name": "blueberries" },
      "pullRequests": {
        "totalCount": 1,
        "edges": [
          {
            "node": {
              "number": 8,
              "title": "Blueberries are a good fruit",
              "state": "CLOSED",
              "url": "https://github.com/cli/cli/pull/8",
              "headRefName": "blueberries"
            }
          }
        ]
      }
    },
    "viewerCreated": {
      "totalCount": 0,
      "edges": []
    },
    "reviewRequested": {
      "totalCount": 0,
      "edges": []
    }
  }
}
`,
	"status/prStatusCurrentBranchMerged.json": `{
  "data": {
    "repository": {
      "defaultBranchRef": { "name": "master" },
      "pullRequests": {
        "totalCount": 1,
        "edges": [
          {
            "node": {
              "number": 8,
              "title": "Blueberries are a good fruit",
              "state": "MERGED",
              "url": "https://github.com/cli/cli/pull/8",
              "headRefName": "blueberries",
              "reviewDecision": "CHANGES_REQUESTED"
            }
          }
        ]
      }
    },
    "viewerCreated": {
      "totalCount": 0,
      "edges": []
    },
    "reviewRequested": {
      "totalCount": 0,
      "edges": []
    }
  }
}
`,
	"status/prStatusCurrentBranchMergedOnDefaultBranch.json": `{
  "data": {
    "repository": {
      "defaultBranchRef": { "name": "blueberries" },
      "pullRequests": {
        "totalCount": 1,
        "edges": [
          {
            "node": {
              "number": 8,
              "title": "Blueberries are a good fruit",
              "state": "MERGED",
              "url": "https://github.com/cli/cli/pull/8",
              "headRefName": "blueberries"
            }
          }
        ]
      }
    },
    "viewerCreated": {
      "totalCount": 0,
      "edges": []
    },
    "reviewRequested": {
      "totalCount": 0,
      "edges": []
    }
  }
}
`,
	"checks/allPassing.json": `{
  "data": {
    "node": {
      "statusCheckRollup": {
        "nodes": [
          {
            "commit": {
              "oid": "abc",
              "statusCheckRollup": {
                "contexts": {
                  "nodes": [
                    {
                      "conclusion": "SUCCESS",
                      "status": "COMPLETED",
                      "name": "cool tests",
                      "completedAt": "2020-08-27T19:00:12Z",
                      "startedAt": "2020-08-27T18:58:46Z",
                      "detailsUrl": "sweet link"
                    },
                    {
                      "conclusion": "SUCCESS",
                      "status": "COMPLETED",
                      "name": "rad tests",
                      "completedAt": "2020-08-27T19:00:12Z",
                      "startedAt": "2020-08-27T18:58:46Z",
                      "detailsUrl": "sweet link"
                    },
                    {
                      "conclusion": "SUCCESS",
                      "status": "COMPLETED",
                      "name": "awesome tests",
                      "completedAt": "2020-08-27T19:00:12Z",
                      "startedAt": "2020-08-27T18:58:46Z",
                      "detailsUrl": "sweet link"
                    }
                  ]
                }
              }
            }
          }
        ]
      }
    }
  }
}
`,
	"checks/onlyRequired.json": `{
  "data": {
    "node": {
      "statusCheckRollup": {
        "nodes": [
          {
            "commit": {
              "oid": "abc",
              "statusCheckRollup": {
                "contexts": {
                  "nodes": [
                    {
                      "conclusion": "SUCCESS",
                      "status": "COMPLETED",
                      "name": "cool tests",
                      "completedAt": "2020-08-27T19:00:12Z",
                      "startedAt": "2020-08-27T18:58:46Z",
                      "detailsUrl": "sweet link",
                      "isRequired": true
                    },
                    {
                      "conclusion": "SKIPPED",
                      "status": "COMPLETED",
                      "name": "rad tests",
                      "completedAt": "2020-08-27T19:00:12Z",
                      "startedAt": "2020-08-27T18:58:46Z",
                      "detailsUrl": "sweet link",
                      "isRequired": false
                    },
                    {
                      "conclusion": "SKIPPED",
                      "status": "COMPLETED",
                      "name": "skip tests",
                      "completedAt": "2020-08-27T19:00:12Z",
                      "startedAt": "2020-08-27T18:58:46Z",
                      "detailsUrl": "sweet link",
                      "isRequired": false
                    }
                  ]
                }
              }
            }
          }
        ]
      }
    }
  }
}
`,
	"checks/someCancelled.json": `{
  "data": {
    "node": {
      "statusCheckRollup": {
        "nodes": [
          {
            "commit": {
              "oid": "abc",
              "statusCheckRollup": {
                "contexts": {
                  "nodes": [
                    {
                      "conclusion": "SUCCESS",
                      "status": "COMPLETED",
                      "name": "cool tests",
                      "completedAt": "2020-08-27T19:00:12Z",
                      "startedAt": "2020-08-27T18:58:46Z",
                      "detailsUrl": "sweet link"
                    },
                    {
                      "conclusion": "CANCELLED",
                      "status": "COMPLETED",
                      "name": "sad tests",
                      "completedAt": "2020-08-27T19:00:12Z",
                      "startedAt": "2020-08-27T18:58:46Z",
                      "detailsUrl": "sweet link"
                    },
                    {
                      "conclusion": "SUCCESS",
                      "status": "COMPLETED",
                      "name": "awesome tests",
                      "completedAt": "2020-08-27T19:00:12Z",
                      "startedAt": "2020-08-27T18:58:46Z",
                      "detailsUrl": "sweet link"
                    }
                  ]
                }
              }
            }
          }
        ]
      }
    }
  }
}
`,
	"checks/someFailing.json": `{
  "data": {
    "node": {
      "statusCheckRollup": {
        "nodes": [
          {
            "commit": {
              "oid": "abc",
              "statusCheckRollup": {
                "contexts": {
                  "nodes": [
                    {
                      "conclusion": "SUCCESS",
                      "status": "COMPLETED",
                      "name": "cool tests",
                      "completedAt": "2020-08-27T19:00:12Z",
                      "startedAt": "2020-08-27T18:58:46Z",
                      "detailsUrl": "sweet link"
                    },
                    {
                      "conclusion": "FAILURE",
                      "status": "COMPLETED",
                      "name": "sad tests",
                      "completedAt": "2020-08-27T19:00:12Z",
                      "startedAt": "2020-08-27T18:58:46Z",
                      "detailsUrl": "sweet link"
                    },
                    {
                      "conclusion": "",
                      "status": "IN_PROGRESS",
                      "name": "slow tests",
                      "completedAt": "2020-08-27T19:00:12Z",
                      "startedAt": "2020-08-27T18:58:46Z",
                      "detailsUrl": "sweet link"
                    }
                  ]
                }
              }
            }
          }
        ]
      }
    }
  }
}
`,
	"checks/somePending.json": `{
  "data": {
    "node": {
      "statusCheckRollup": {
        "nodes": [
          {
            "commit": {
              "oid": "abc",
              "statusCheckRollup": {
                "contexts": {
                  "nodes": [
                    {
                      "conclusion": "SUCCESS",
                      "status": "COMPLETED",
                      "name": "cool tests",
                      "completedAt": "2020-08-27T19:00:12Z",
                      "startedAt": "2020-08-27T18:58:46Z",
                      "detailsUrl": "sweet link"
                    },
                    {
                      "conclusion": "SUCCESS",
                      "status": "COMPLETED",
                      "name": "rad tests",
                      "completedAt": "2020-08-27T19:00:12Z",
                      "startedAt": "2020-08-27T18:58:46Z",
                      "detailsUrl": "sweet link"
                    },
                    {
                      "conclusion": "",
                      "status": "IN_PROGRESS",
                      "name": "slow tests",
                      "completedAt": "2020-08-27T19:00:12Z",
                      "startedAt": "2020-08-27T18:58:46Z",
                      "detailsUrl": "sweet link"
                    },
                    {
                      "conclusion": "CANCELLED",
                      "status": "COMPLETED",
                      "name": "sad tests",
                      "completedAt": "2020-08-27T19:00:12Z",
                      "startedAt": "2020-08-27T18:58:46Z",
                      "detailsUrl": "sweet link"
                    }
                  ]
                }
              }
            }
          }
        ]
      }
    }
  }
}
`,
	"checks/someSkipping.json": `{
  "data": {
    "node": {
      "statusCheckRollup": {
        "nodes": [
          {
            "commit": {
              "oid": "abc",
              "statusCheckRollup": {
                "contexts": {
                  "nodes": [
                    {
                      "conclusion": "SUCCESS",
                      "status": "COMPLETED",
                      "name": "cool tests",
                      "completedAt": "2020-08-27T19:00:12Z",
                      "startedAt": "2020-08-27T18:58:46Z",
                      "detailsUrl": "sweet link"
                    },
                    {
                      "conclusion": "SKIPPED",
                      "status": "COMPLETED",
                      "name": "rad tests",
                      "completedAt": "2020-08-27T19:00:12Z",
                      "startedAt": "2020-08-27T18:58:46Z",
                      "detailsUrl": "sweet link"
                    },
                    {
                      "conclusion": "SKIPPED",
                      "status": "COMPLETED",
                      "name": "skip tests",
                      "completedAt": "2020-08-27T19:00:12Z",
                      "startedAt": "2020-08-27T18:58:46Z",
                      "detailsUrl": "sweet link"
                    }
                  ]
                }
              }
            }
          }
        ]
      }
    }
  }
}
`,
	"checks/withDescriptions.json": `{
  "data": {
    "node": {
      "statusCheckRollup": {
        "nodes": [
          {
            "commit": {
              "oid": "abc",
              "statusCheckRollup": {
                "contexts": {
                  "nodes": [
                    {
                      "conclusion": "SUCCESS",
                      "status": "COMPLETED",
                      "name": "cool tests",
                      "description": "cool description",
                      "completedAt": "2020-08-27T19:00:12Z",
                      "startedAt": "2020-08-27T18:58:46Z",
                      "detailsUrl": "sweet link"
                    },
                    {
                      "conclusion": "SUCCESS",
                      "status": "COMPLETED",
                      "name": "rad tests",
                      "description": "rad description",
                      "completedAt": "2020-08-27T19:00:12Z",
                      "startedAt": "2020-08-27T18:58:46Z",
                      "detailsUrl": "sweet link"
                    },
                    {
                      "conclusion": "SUCCESS",
                      "status": "COMPLETED",
                      "name": "awesome tests",
                      "description": "awesome description",
                      "completedAt": "2020-08-27T19:00:12Z",
                      "startedAt": "2020-08-27T18:58:46Z",
                      "detailsUrl": "sweet link"
                    }
                  ]
                }
              }
            }
          }
        ]
      }
    }
  }
}
`,
	"checks/withEvents.json": `{
  "data": {
    "node": {
      "statusCheckRollup": {
        "nodes": [
          {
            "commit": {
              "oid": "abc",
              "statusCheckRollup": {
                "contexts": {
                  "nodes": [
                    {
                      "conclusion": "SUCCESS",
                      "status": "COMPLETED",
                      "name": "cool tests",
                      "description": "cool description",
                      "completedAt": "2020-08-27T19:00:12Z",
                      "startedAt": "2020-08-27T18:58:46Z",
                      "detailsUrl": "sweet link",
                      "checkSuite": {
                        "workflowRun": {
                          "event": "pull_request",
                          "workflow": {
                            "name": "tests"
                          }
                        }
                      }
                    },
                    {
                      "conclusion": "SUCCESS",
                      "status": "COMPLETED",
                      "name": "cool tests",
                      "description": "cool description",
                      "completedAt": "2020-08-27T19:00:12Z",
                      "startedAt": "2020-08-27T18:58:46Z",
                      "detailsUrl": "sweet link",
                      "checkSuite": {
                        "workflowRun": {
                          "event": "push",
                          "workflow": {
                            "name": "tests"
                          }
                        }
                      }
                    }
                  ]
                }
              }
            }
          }
        ]
      }
    }
  }
}
`,
	"checks/withStatuses.json": `{
  "data": {
    "node": {
      "statusCheckRollup": {
        "nodes": [
          {
            "commit": {
              "oid": "abc",
              "statusCheckRollup": {
                "contexts": {
                  "nodes": [
                    {
                      "conclusion": "SUCCESS",
                      "status": "COMPLETED",
                      "name": "cool tests",
                      "completedAt": "2020-08-27T19:00:12Z",
                      "startedAt": "2020-08-27T18:58:46Z",
                      "detailsUrl": "sweet link"
                    },
                    {
                      "conclusion": "SUCCESS",
                      "status": "COMPLETED",
                      "name": "rad tests",
                      "completedAt": "2020-08-27T19:00:12Z",
                      "startedAt": "2020-08-27T18:58:46Z",
                      "detailsUrl": "sweet link"
                    },
                    {
                      "state": "FAILURE",
                      "name": "a status",
                      "targetUrl": "sweet link"
                    }
                  ]
                }
              }
            }
          }
        ]
      }
    }
  }
}
`,
	"checks/withoutEvents.json": `{
  "data": {
    "node": {
      "statusCheckRollup": {
        "nodes": [
          {
            "commit": {
              "oid": "abc",
              "statusCheckRollup": {
                "contexts": {
                  "nodes": [
                    {
                      "conclusion": "SUCCESS",
                      "status": "COMPLETED",
                      "name": "cool tests",
                      "description": "cool description",
                      "completedAt": "2020-08-27T19:00:12Z",
                      "startedAt": "2020-08-27T18:58:46Z",
                      "detailsUrl": "sweet link",
                      "checkSuite": {
                        "workflowRun": {
                          "workflow": {
                            "name": "tests"
                          }
                        }
                      }
                    },
                    {
                      "conclusion": "SUCCESS",
                      "status": "COMPLETED",
                      "name": "cool tests",
                      "description": "cool description",
                      "completedAt": "2020-08-27T19:00:12Z",
                      "startedAt": "2020-08-27T18:58:46Z",
                      "detailsUrl": "sweet link",
                      "checkSuite": {
                        "workflowRun": {
                          "workflow": {
                            "name": "tests"
                          }
                        }
                      }
                    }
                  ]
                }
              }
            }
          }
        ]
      }
    }
  }
}
`,
}
