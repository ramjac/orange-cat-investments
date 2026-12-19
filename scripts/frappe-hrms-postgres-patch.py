"""Patch hrms (version-15) and frappe core for PostgreSQL.

The frappe/erpnext:v15 image ships hrms code that assumes MySQL, where
double-quoted string literals are accepted in raw SQL. PostgreSQL treats
them as column identifiers, so install-time patches abort with
UndefinedColumn. This rewrites the affected code. It also fixes a frappe
core bug where validate_link_filters json-decodes values that PostgreSQL
already returns as parsed objects, breaking every doctype save touching a
field with link filters. Idempotent: files are rewritten to a fixed
known-good state. Run inside the bench env on the Frappe pod, from the
bench directory.
"""

import pathlib
import re

PATCH_DIR = pathlib.Path("/home/frappe/frappe-bench/apps/hrms/hrms/patches/post_install")
FRAPPE_DOCTYPE_PY = pathlib.Path(
    "/home/frappe/frappe-bench/apps/frappe/frappe/core/doctype/doctype/doctype.py"
)

LINK_FILTERS_OLD = (
    '\t\ttry:\n'
    '\t\t\tlink_filters = json.loads(link_filters_value)\n'
    '\t\texcept (TypeError, ValueError):'
)

LINK_FILTERS_NEW = (
    '\t\ttry:\n'
    '\t\t\t# PostgreSQL returns JSON columns as parsed objects, so only\n'
    '\t\t\t# decode when the value is still a string.\n'
    '\t\t\tif isinstance(link_filters_value, str):\n'
    '\t\t\t\tlink_filters = json.loads(link_filters_value)\n'
    '\t\t\telse:\n'
    '\t\t\t\tlink_filters = link_filters_value\n'
    '\t\texcept (TypeError, ValueError):'
)

PAYROLL_SETTING_LITERALS = [
    "HR Settings",
    "encrypt_salary_slips_in_emails",
    "email_salary_slip_to_employee",
    "daily_wages_fraction_for_half_day",
    "disable_rounded_total",
    "include_holidays_in_total_working_days",
    "max_working_hours_against_timesheet",
    "payroll_based_on",
    "password_policy",
]

RENAME_STOP_PATCH = '''import frappe
from frappe.model.utils.rename_field import rename_field


def execute():
\tfrappe.reload_doc("hr", "doctype", "hr_settings")

\t# Fresh installs already ship the renamed field; running the rename
\t# would hit frappe core user-settings SQL that is incompatible with
\t# PostgreSQL, so skip when the legacy field is absent.
\tif not frappe.db.exists("DocField", {"parent": "HR Settings", "fieldname": "stop_birthday_reminders"}):
\t\treturn

\told_value = frappe.db.get_single_value("HR Settings", "stop_birthday_reminders")

\trename_field("HR Settings", "stop_birthday_reminders", "send_birthday_reminders")

\tfrappe.db.set_single_value("HR Settings", "send_birthday_reminders", 1 if old_value == 0 else 0)
'''

EMPLOYEE_ADVANCE_STATUS_PATCH = '''import frappe


def execute():
\tadvance = frappe.qb.DocType("Employee Advance")
\t(
\t\tfrappe.qb.update(advance)
\t\t.set(advance.status, "Returned")
\t\t.where(
\t\t\t(advance.docstatus == 1)
\t\t\t& (advance.return_amount > 0)
\t\t\t& (advance.paid_amount == advance.return_amount)
\t\t\t& (advance.status == "Paid")
\t\t)
\t).run()

\t(
\t\tfrappe.qb.update(advance)
\t\t.set(advance.status, "Partly Claimed and Returned")
\t\t.where(
\t\t\t(advance.docstatus == 1)
\t\t\t& (advance.claimed_amount > 0)
\t\t\t& (advance.return_amount > 0)
\t\t\t& (advance.paid_amount == (advance.return_amount + advance.claimed_amount))
\t\t\t& (advance.status == "Paid")
\t\t)
\t).run()
'''

PERF_RENAME_OLD = (
    'def rename_fields():\n'
    '\ttry:\n'
    '\t\trename_field("Appraisal Template", "kra_title", "template_title")\n'
    '\t\trename_field("Appraisal", "kra_template", "appraisal_template")\n'
    '\n'
    '\texcept Exception as e:\n'
    '\t\tif e.args[0] != 1054:\n'
    '\t\t\traise'
)

PERF_RENAME_NEW = (
    'def rename_fields():\n'
    '\t# Legacy fields are absent on fresh installs; renaming them would hit\n'
    '\t# frappe core user-settings SQL that is incompatible with PostgreSQL.\n'
    '\tif not frappe.db.has_column("Appraisal Template", "kra_title"):\n'
    '\t\treturn\n'
    '\tif not frappe.db.has_column("Appraisal", "kra_template"):\n'
    '\t\treturn\n'
    '\trename_field("Appraisal Template", "kra_title", "template_title")\n'
    '\trename_field("Appraisal", "kra_template", "appraisal_template")'
)


def main() -> None:
    doctype_py = FRAPPE_DOCTYPE_PY
    if doctype_py.exists():
        doctype_source = doctype_py.read_text()
        if LINK_FILTERS_OLD in doctype_source:
            doctype_py.write_text(doctype_source.replace(LINK_FILTERS_OLD, LINK_FILTERS_NEW, 1))
        elif LINK_FILTERS_NEW not in doctype_source:
            raise SystemExit("validate_link_filters pattern not found in %s" % doctype_py)

    path = PATCH_DIR / "move_payroll_setting_separately_from_hr_settings.py"
    source = path.read_text()
    for literal in PAYROLL_SETTING_LITERALS:
        source = source.replace('"{}"'.format(literal), "'{}'".format(literal))
    path.write_text(source)

    tax_slabs = PATCH_DIR / "move_tax_slabs_from_payroll_period_to_income_tax_slab.py"
    tax_slabs.write_text(tax_slabs.read_text().replace('"Income Tax Slab"', "'Income Tax Slab'"))

    (PATCH_DIR / "rename_stop_to_send_birthday_reminders.py").write_text(RENAME_STOP_PATCH)

    (PATCH_DIR / "update_employee_advance_status.py").write_text(EMPLOYEE_ADVANCE_STATUS_PATCH)

    perf_path = PATCH_DIR / "update_performance_module_changes.py"
    perf_source = perf_path.read_text()
    if PERF_RENAME_OLD in perf_source:
        perf_path.write_text(perf_source.replace(PERF_RENAME_OLD, PERF_RENAME_NEW))

    offenders = []
    for file in sorted(PATCH_DIR.glob("*.py")):
        text = file.read_text()
        for match in re.finditer(r'db\.sql\(\s*f?"""(.*?)"""', text, re.S):
            for literal in re.findall(r'"[A-Za-z_ ]{3,}"', match.group(1)):
                offenders.append((file.name, literal))
    if offenders:
        raise SystemExit("double-quoted SQL literals remain: %r" % (offenders,))
    print("HRMS_PG_PATCHED")


if __name__ == "__main__":
    main()
